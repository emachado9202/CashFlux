// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"bytes"
	"context"
	"errors"
	"syscall/js"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
	"github.com/monstercameron/CashFlux/internal/sharedws"
	uiw "github.com/monstercameron/CashFlux/internal/ui"
	"github.com/monstercameron/CashFlux/internal/ui/tw"
	"github.com/monstercameron/CashFlux/internal/uistate"
	"github.com/monstercameron/GoWebComponents/v8/css"
	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	uic "github.com/monstercameron/GoWebComponents/v8/ui"
)

// sharingRole is how this account relates to the active workspace.
type sharingRole string

const (
	sharingRoleLoading   sharingRole = "loading"
	sharingRoleOff       sharingRole = "off"
	sharingRoleUnshared  sharingRole = "unshared"
	sharingRoleOwner     sharingRole = "owner"
	sharingRoleMember    sharingRole = "member"
	sharingRoleNoSupport sharingRole = "unsupported"
)

// sharingInfo is what the Sharing card shows.
type sharingInfo struct {
	Role       sharingRole
	OwnerName  string
	Members    []backendrpc.WorkspaceMember
	Invites    []sharedws.PendingInvite
	Approved   []sharedws.Approval
	SharedWith []backendrpc.SharedWorkspace
	LastAuthor string
	JoinOwner  string
	Error      string
	// Unconfirmed maps members this account has not confirmed to the
	// security code of the keys the server reports for them.
	Unconfirmed map[string]string
	// SelfCode is this account's own security code, which a member reads
	// to the owner when asked to confirm.
	SelfCode string
}

// loadSharingInfo gathers the card's state, approving any accepted invites
// on the way (the owner's device completes approvals whenever it is open).
func loadSharingInfo(ctx context.Context) sharingInfo {
	if !joinStorageReady() || !datasetEncryptionActive() || !backendConnectionActive(uistate.LoadPrefs().Normalize()) {
		return sharingInfo{Role: sharingRoleOff}
	}
	info := sharingInfo{Role: sharingRoleUnshared}
	if p, ok := loadPendingJoin(); ok && p.Verified {
		info.JoinOwner = ownerDisplayName(p.OwnerUsername, p.OwnerUserID)
	}
	account, _, err := ensureSharingAccount(ctx)
	if err != nil {
		if rpcprotocol.IsCode(err, "Unimplemented") {
			return sharingInfo{Role: sharingRoleNoSupport}
		}
		info.Error = customSyncErrorMessage(err, uistate.T("share.loadFailed"))
		return info
	}
	info.SelfCode = account.Keys.Fingerprint()
	localID := activeWorkspaceID()
	if b, ok := memberBindingFor(localID); ok {
		info.Role = sharingRoleMember
		info.OwnerName = ownerDisplayName(b.OwnerUsername, b.OwnerUserID)
	} else if m, ok := sharingMark(localID); ok && m.Migrated {
		info.Role = sharingRoleOwner
		if approved, err := approveActiveWorkspace(ctx); err != nil {
			info.Error = customSyncErrorMessage(err, uistate.T("share.approveFailed"))
		} else {
			info.Approved = approved
		}
		if _, pending := m.Rotation(); pending {
			var unconfirmed errSharingUnconfirmed
			if err := resumeSharingRotation(ctx); errors.As(err, &unconfirmed) {
				info.Error = unconfirmed.Error()
			} else if err != nil {
				info.Error = customSyncErrorMessage(err, uistate.T("share.rotateFailed"))
			}
		}
		s := loadSharingState()
		info.Invites = s.InvitesFor(localID, time.Now())
	}
	if info.Role != sharingRoleUnshared {
		members, err := listWorkspaceMembers(ctx)
		if err != nil && info.Role == sharingRoleMember && (rpcprotocol.IsCode(err, "PermissionDenied") || rpcprotocol.IsCode(err, "NotFound")) {
			info.Error = uistate.T("share.noLongerMember", info.OwnerName)
		} else if err != nil && info.Error == "" {
			info.Error = customSyncErrorMessage(err, uistate.T("share.loadFailed"))
		}
		info.Members = members
		info.LastAuthor = lastChangeAuthor(localID)
		if info.Role == sharingRoleOwner && err == nil {
			info.Unconfirmed = unconfirmedSharingMembers(ctx, localID, members)
		}
	}
	if list, err := (sharingRPC{}).ListSharedWorkspaces(ctx, backendrpc.ListSharedWorkspacesRequest{}); err == nil {
		state := loadSharingState()
		for _, w := range list.Items {
			if _, bound := state.MemberLocalID(w.OwnerUserID, w.Workspace); !bound {
				info.SharedWith = append(info.SharedWith, w)
			}
		}
	}
	return info
}

// SharingCard is the Cloud settings card for sharing the active workspace
// with another person, and for workspaces shared with this account.
func SharingCard() uic.Node {
	info := uic.UseState(sharingInfo{Role: sharingRoleLoading})
	rev := uic.UseState(0)
	busy := uic.UseState("")
	link := uic.UseState("")
	bump := func() { rev.Update(func(n int) int { return n + 1 }) }

	uic.UseEffect(func() func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		go func() {
			next := loadSharingInfo(ctx)
			if ctx.Err() == nil {
				info.Set(next)
			}
		}()
		return cancel
	}, rev.Get())
	cur := info.Get()
	// While invites are outstanding, keep checking so the invitee is added
	// as soon as they accept.
	uic.UseEffect(func() func() {
		if cur.Role != sharingRoleOwner || len(cur.Invites) == 0 {
			return nil
		}
		t := time.AfterFunc(10*time.Second, bump)
		return func() { t.Stop() }
	}, cur.Role, len(cur.Invites), rev.Get())

	run := func(label string, task func(ctx context.Context) error) {
		if busy.Get() != "" {
			return
		}
		busy.Set(label)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			err := task(ctx)
			busy.Set("")
			if err != nil {
				uistate.PostNotice(customSyncErrorMessage(err, uistate.T("share.failed")), true)
			}
			bump()
		}()
	}
	newInvite := func(ctx context.Context) error {
		invite, err := createSharingInvite(ctx)
		if err != nil {
			return err
		}
		link.Set(invite.Link)
		return nil
	}
	onShare := func() {
		uistate.ConfirmModalLabeled(uistate.T("share.confirm"), uistate.T("share.confirmAction"), false, func(ok bool) {
			if !ok {
				return
			}
			run(uistate.T("share.progressSync"), func(ctx context.Context) error {
				if err := shareActiveWorkspace(ctx, func(step string) { busy.Set(step) }); err != nil {
					return err
				}
				return newInvite(ctx)
			})
		})
	}
	onInvite := func() { run(uistate.T("share.creatingLink"), newInvite) }
	onCopy := func() {
		if cb := js.Global().Get("navigator").Get("clipboard"); cb.Truthy() && link.Get() != "" {
			cb.Call("writeText", link.Get())
			uistate.PostNotice(uistate.T("share.copied"), false)
		}
	}
	onRevoke := func(tokenHash string) {
		uistate.ConfirmModalLabeled(uistate.T("share.revokeConfirm"), uistate.T("share.revoke"), true, func(ok bool) {
			if ok {
				run(uistate.T("share.working"), func(ctx context.Context) error { return revokeSharingInvite(ctx, tokenHash) })
			}
		})
	}
	onRemove := func(m backendrpc.WorkspaceMember) {
		uistate.ConfirmModalLabeled(uistate.T("share.removeConfirm", m.Username), uistate.T("share.remove"), true, func(ok bool) {
			if ok {
				run(uistate.T("share.removing"), func(ctx context.Context) error { return removeSharingMember(ctx, m.UserID) })
			}
		})
	}
	var openShared func(w backendrpc.SharedWorkspace, code string)
	openShared = func(w backendrpc.SharedWorkspace, code string) {
		run(uistate.T("share.working"), func(ctx context.Context) error {
			err := openSharedOnThisDevice(ctx, w, code)
			var confirm errConfirmOwner
			if errors.As(err, &confirm) {
				// The owner's keys were never confirmed by this account: show
				// their security code and ask before trusting them.
				uistate.ConfirmModalLabeled(uistate.T("share.confirmOwnerPrompt", ownerDisplayName(w.OwnerUsername, w.OwnerUserID), confirm.code), uistate.T("share.confirmMatches"), false, func(ok bool) {
					if ok {
						openShared(w, confirm.code)
					}
				})
				return nil
			}
			return err
		})
	}
	onOpenShared := func(w backendrpc.SharedWorkspace) { openShared(w, "") }
	onConfirmMember := func(m backendrpc.WorkspaceMember, code string) {
		uistate.ConfirmModalLabeled(uistate.T("share.confirmMemberPrompt", ownerDisplayName(m.Username, m.UserID), code), uistate.T("share.confirmMatches"), false, func(ok bool) {
			if ok {
				run(uistate.T("share.working"), func(ctx context.Context) error {
					sharingCatchUpDone.Store(false)
					return confirmSharingMember(ctx, m.UserID, code)
				})
			}
		})
	}

	working := busy.Get()
	var body uic.Node
	switch cur.Role {
	case sharingRoleLoading:
		body = P(css.Class(tw.FontMD, tw.TextDim), Attr("role", "status"), uistate.T("share.loading"))
	case sharingRoleOff:
		body = P(css.Class(tw.FontMD, tw.TextDim), uistate.T("share.needsSync"))
	case sharingRoleNoSupport:
		body = P(css.Class(tw.FontMD, tw.TextDim), uistate.T("share.unsupported"))
	case sharingRoleUnshared:
		body = Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap3),
			P(css.Class(tw.FontMD), uistate.T("share.intro")),
			P(css.Class(tw.FontSM, tw.TextDim), uistate.T("share.backupFirst")),
			Div(css.Class(tw.Flex, tw.Gap2, "flex-wrap"),
				uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("share.downloadBackup"), TestID: "share-backup", OnClick: func() { exportWorkspace(activeWorkspaceID()) }}),
				uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("share.start"), TestID: "share-start", Kind: cloudActionPrimary, Disabled: working != "", OnClick: onShare}),
			),
		)
	case sharingRoleOwner:
		body = Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap3),
			P(css.Class(tw.FontMD), uistate.T("share.ownerIntro")),
			uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("share.invite"), TestID: "share-invite", Kind: cloudActionPrimary, Disabled: working != "", OnClick: onInvite}),
			If(link.Get() != "", Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap2), Attr("data-testid", "share-link-box"),
				P(css.Class(tw.FontSM), uistate.T("share.linkIntro")),
				Input(css.Class("set-input"), Type("text"), Attr("readonly", "readonly"), Attr("aria-label", uistate.T("share.linkLabel")),
					// Read-only, so nobody types into it: the value is set as the
					// field is created, not after a later sweep, and the field is
					// never seen empty.
					Attr("data-testid", "share-link"), Value(link.Get())),
				uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("share.copy"), TestID: "share-copy", OnClick: onCopy}),
			)),
			If(len(cur.Invites) > 0, Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap1),
				H4(css.Class(tw.FontSM, tw.FontSemibold), uistate.T("share.pendingTitle")),
				Ul(css.Class("setting-rows"), MapKeyed(cur.Invites, func(p sharedws.PendingInvite) any { return p.TokenHash }, func(p sharedws.PendingInvite) uic.Node {
					return uic.CreateElement(shareInviteRow, shareInviteRowProps{Invite: p, OnRevoke: onRevoke})
				})),
			)),
		)
	case sharingRoleMember:
		body = Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap2),
			P(css.Class(tw.FontMD), Attr("data-testid", "share-member-intro"), uistate.T("share.memberIntro", cur.OwnerName)),
			If(cur.SelfCode != "", P(css.Class(tw.FontSM, tw.TextDim), Attr("data-testid", "share-self-code"), uistate.T("share.selfCode", cur.SelfCode))),
		)
	}
	approvals := make([]any, 0, len(cur.Approved))
	for _, a := range cur.Approved {
		switch {
		case a.Rejected:
			approvals = append(approvals, uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutDanger, Live: uiw.CalloutLiveAlert, Body: Span(uistate.T("share.rejected", a.Username))}))
		case !a.Unknown:
			approvals = append(approvals, uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutOK, Live: uiw.CalloutLiveStatus, Body: Span(uistate.T("share.approved", a.Username, a.Fingerprint))}))
		}
	}
	return uiw.Card(uiw.CardProps{
		TestID: "sharing-card",
		Header: Div(css.Class("card-head"),
			H3(css.Class(tw.FontLG, tw.FontSemibold), uistate.T("share.title")),
			If(cur.Role == sharingRoleOwner || cur.Role == sharingRoleMember, uiw.Pill(uiw.PillProps{Label: uistate.T("share.sharedPill"), Tone: uiw.PillPositive})),
		),
		Body: Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap3), Attr("data-sharing-role", string(cur.Role)),
			If(working != "", P(css.Class(tw.FontSM, tw.TextDim), Attr("role", "status"), Attr("data-testid", "share-busy"), working)),
			If(cur.Error != "", uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutWarn, Live: uiw.CalloutLiveStatus, Body: Span(cur.Error)})),
			If(cur.JoinOwner != "", uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutInfo, Body: Span(uistate.T("share.finishJoin", cur.JoinOwner)),
				Action: A(css.Class("btn btn-sm"), Href(uistate.RoutePath("/join")), uistate.T("share.finishJoinAction"))})),
			Fragment(approvals...),
			body,
			If(len(cur.Members) > 0, Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap1),
				H4(css.Class(tw.FontSM, tw.FontSemibold), uistate.T("share.membersTitle")),
				Ul(css.Class("setting-rows"), Attr("data-testid", "share-members"), MapKeyed(cur.Members, func(m backendrpc.WorkspaceMember) any { return m.UserID }, func(m backendrpc.WorkspaceMember) uic.Node {
					code, unconfirmed := cur.Unconfirmed[m.UserID]
					return uic.CreateElement(shareMemberRow, shareMemberRowProps{Member: m, CanRemove: cur.Role == sharingRoleOwner && m.Role != backendrpc.WorkspaceRoleOwner, OnRemove: onRemove,
						Unconfirmed: unconfirmed, Code: code, OnConfirm: onConfirmMember})
				})),
				If(cur.Role == sharingRoleOwner, P(css.Class(tw.FontXS, tw.TextDim), uistate.T("share.removeNote"))),
			)),
			If(cur.LastAuthor != "", P(css.Class(tw.FontSM, tw.TextDim), Attr("data-testid", "share-last-author"), uistate.T("share.lastChangeBy", cur.LastAuthor))),
			If(len(cur.SharedWith) > 0, Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap1),
				H4(css.Class(tw.FontSM, tw.FontSemibold), uistate.T("share.sharedWithYou")),
				Ul(css.Class("setting-rows"), MapKeyed(cur.SharedWith, func(w backendrpc.SharedWorkspace) any { return w.OwnerUserID + "/" + w.Workspace }, func(w backendrpc.SharedWorkspace) uic.Node {
					return uic.CreateElement(shareOpenRow, shareOpenRowProps{Workspace: w, OnOpen: onOpenShared})
				})),
			)),
		),
	})
}

type shareInviteRowProps struct {
	Invite   sharedws.PendingInvite
	OnRevoke func(string)
}

func shareInviteRow(p shareInviteRowProps) uic.Node {
	return uiw.SettingRow(uiw.SettingRowProps{
		Title:       uistate.T("share.pendingInvite"),
		Description: uistate.T("share.expires", p.Invite.ExpiresAt.Local().Format("Jan 2, 3:04 PM")),
		Action: uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("share.revoke"), TestID: "share-revoke", Kind: cloudActionDanger,
			OnClick: func() { p.OnRevoke(p.Invite.TokenHash) }}),
	})
}

type shareMemberRowProps struct {
	Member    backendrpc.WorkspaceMember
	CanRemove bool
	OnRemove  func(backendrpc.WorkspaceMember)
	// Unconfirmed is set when this account has not confirmed the member's
	// keys; Code is the security code to compare before confirming.
	Unconfirmed bool
	Code        string
	OnConfirm   func(backendrpc.WorkspaceMember, string)
}

func shareMemberRow(p shareMemberRowProps) uic.Node {
	role := uistate.T("share.roleEditor")
	if p.Member.Role == backendrpc.WorkspaceRoleOwner {
		role = uistate.T("share.roleOwner")
	} else if p.Unconfirmed {
		role = uistate.T("share.roleUnconfirmed", ownerDisplayName(p.Member.Username, p.Member.UserID))
	} else if !p.Member.HasCurrentWrap {
		role = uistate.T("share.roleFinishing")
	}
	var actions []any
	if p.CanRemove && p.Unconfirmed && p.Code != "" {
		actions = append(actions, uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("share.confirmMember"), TestID: "share-confirm-" + p.Member.Username,
			OnClick: func() { p.OnConfirm(p.Member, p.Code) }}))
	}
	if p.CanRemove {
		actions = append(actions, uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("share.remove"), TestID: "share-remove-" + p.Member.Username, Kind: cloudActionDanger,
			OnClick: func() { p.OnRemove(p.Member) }}))
	}
	var action uic.Node
	if len(actions) > 0 {
		action = Div(append([]any{css.Class(tw.Flex, tw.Gap2)}, actions...)...)
	}
	return uiw.SettingRow(uiw.SettingRowProps{Title: ownerDisplayName(p.Member.Username, p.Member.UserID), Description: role, Action: action})
}

type shareOpenRowProps struct {
	Workspace backendrpc.SharedWorkspace
	OnOpen    func(backendrpc.SharedWorkspace)
}

func shareOpenRow(p shareOpenRowProps) uic.Node {
	return uiw.SettingRow(uiw.SettingRowProps{
		Title:       uistate.T("share.sharedBy", ownerDisplayName(p.Workspace.OwnerUsername, p.Workspace.OwnerUserID)),
		Description: uistate.T("share.openHere"),
		Action: uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("share.open"), TestID: "share-open-shared",
			OnClick: func() { p.OnOpen(p.Workspace) }}),
	})
}

// errConfirmOwner asks the person to confirm an owner's security code
// before this account trusts the owner's keys.
type errConfirmOwner struct{ code string }

func (e errConfirmOwner) Error() string { return uistate.T("share.confirmOwnerNeeded") }

// openSharedOnThisDevice opens, on another device of a member, a workspace
// this account already belongs to. The owner's keys come from the account's
// sealed bundle, where the device that joined pinned them; the server's copy
// must match. When the bundle holds no pin (the account joined before pins
// were kept there), the owner's security code is shown and the person must
// confirm it (confirmedCode) before the keys are trusted and pinned.
func openSharedOnThisDevice(ctx context.Context, w backendrpc.SharedWorkspace, confirmedCode string) error {
	account, ident, err := ensureSharingAccount(ctx)
	if err != nil {
		return err
	}
	resp, err := (sharingRPC{}).GetMyKeyWraps(ctx, backendrpc.GetMyKeyWrapsRequest{Owner: w.OwnerUserID, Workspace: w.Workspace})
	if err != nil {
		return err
	}
	if len(resp.OwnerSignPublic) == 0 {
		return errors.New(uistate.T("share.ownerKeysMissing"))
	}
	pin, pinned := sharingPins().Owner(w.OwnerUserID)
	if !pinned {
		reloadSharingPins(ctx)
		pin, pinned = sharingPins().Owner(w.OwnerUserID)
	}
	ownerSign := pin.SignPublic
	switch {
	case pinned && !bytes.Equal(pin.SignPublic, resp.OwnerSignPublic):
		sharingLog().Warn("server reported owner keys that differ from the pinned ones", "owner", w.OwnerUserID)
		return errors.New(uistate.T("share.ownerKeyChanged", ownerDisplayName(w.OwnerUsername, w.OwnerUserID)))
	case !pinned:
		keys, err := (sharingRPC{}).GetAccountKeys(ctx, backendrpc.GetAccountKeysRequest{UserID: w.OwnerUserID})
		if err != nil {
			return err
		}
		owner := publicKeysOf(keys.SignPublic, keys.KEMPublic)
		if !keys.Found || owner.Validate() != nil || !bytes.Equal(owner.SignPublic, resp.OwnerSignPublic) {
			return errors.New(uistate.T("share.ownerKeysMissing"))
		}
		if confirmedCode == "" || confirmedCode != owner.Fingerprint() {
			return errConfirmOwner{code: owner.Fingerprint()}
		}
		if err := updateSharingPins(ctx, func(p *sharedws.AccountPins) bool { return p.PinOwner(w.OwnerUserID, owner) }); err != nil {
			return err
		}
		ownerSign = owner.SignPublic
	}
	state := loadSharingState()
	localID, bound := state.MemberLocalID(w.OwnerUserID, w.Workspace)
	if !bound {
		localID = newSharedLocalID()
	}
	b := sharedws.Binding{ServerID: ident.ServerID, OwnerUserID: w.OwnerUserID, OwnerUsername: w.OwnerUsername, WorkspaceID: w.Workspace,
		SelfUserID: ident.UserID, LocalID: localID, OwnerSign: append([]byte(nil), ownerSign...)}
	chain, err := sharedws.OpenMemberKeys(ctx, sharingRPC{}, account.Keys, b)
	if err != nil {
		if sharedws.IsAwaiting(err) {
			return errors.New(uistate.T("join.waiting", ownerDisplayName(w.OwnerUsername, w.OwnerUserID)))
		}
		return err
	}
	storeChain(localID, chain)
	if err := updateSharingState(func(s *sharedws.LocalState) error {
		m, ok := s.Mark(localID)
		if !ok {
			m = sharedws.WorkspaceMark{Fresh: true}
		}
		m.Binding = b
		s.SetMark(m)
		return nil
	}); err != nil {
		return err
	}
	openSharedLocalWorkspace(localID, uistate.T("join.workspaceName", ownerDisplayName(w.OwnerUsername, w.OwnerUserID)))
	return nil
}
