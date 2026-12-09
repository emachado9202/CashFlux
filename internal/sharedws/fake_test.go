// SPDX-License-Identifier: MIT

package sharedws

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
)

// fakeServer is an in-memory model of the Sharing service with the same
// rules the real server enforces that the client depends on.
type fakeServer struct {
	mu       sync.Mutex
	users    map[string]string // id -> username
	accounts map[string]backendrpc.GetAccountKeysResponse
	invites  map[string]*fakeInvite // token hash -> invite
	members  map[string][]string    // owner/ws -> member ids (join order)
	wraps    map[string]map[int64][]byte
	failPut  error
	// failGetWraps, when set, fails GetMyKeyWraps (a network error).
	failGetWraps error
	// putWraps counts PutKeyWraps calls.
	putWraps int
}

type fakeInvite struct {
	owner, ws    string
	proof        []byte
	accepted     string
	sign, kem    []byte
	inviteeProof []byte
	completed    bool
	revoked      bool
}

func newFakeServer(users ...string) *fakeServer {
	s := &fakeServer{
		users:    map[string]string{},
		accounts: map[string]backendrpc.GetAccountKeysResponse{},
		invites:  map[string]*fakeInvite{},
		members:  map[string][]string{},
		wraps:    map[string]map[int64][]byte{},
	}
	for _, u := range users {
		s.users[u] = "name-" + u
	}
	return s
}

func wsKey(owner, ws string) string { return owner + "/" + ws }
func wrapKey(owner, ws, member string) string {
	return owner + "/" + ws + "/" + member
}

type fakeClient struct {
	s    *fakeServer
	user string
}

func (s *fakeServer) as(user string) *fakeClient { return &fakeClient{s: s, user: user} }

var errDenied = errors.New("permission denied")

func (c *fakeClient) isMember(owner, ws string) bool {
	if owner == c.user {
		return true
	}
	for _, m := range c.s.members[wsKey(owner, ws)] {
		if m == c.user {
			return true
		}
	}
	return false
}

func (c *fakeClient) PutAccountKeys(_ context.Context, req backendrpc.PutAccountKeysRequest) (backendrpc.PutAccountKeysResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.s.failPut != nil {
		return backendrpc.PutAccountKeysResponse{}, c.s.failPut
	}
	cur, ok := c.s.accounts[c.user]
	if (!ok && req.ExpectedVersion != 0) || (ok && cur.Version != req.ExpectedVersion) {
		return backendrpc.PutAccountKeysResponse{Version: cur.Version}, nil
	}
	next := cur.Version + 1
	c.s.accounts[c.user] = backendrpc.GetAccountKeysResponse{Found: true, UserID: c.user, Username: c.s.users[c.user],
		SignPublic: req.SignPublic, KEMPublic: req.KEMPublic, PrivateBundle: req.PrivateBundle, Version: next}
	return backendrpc.PutAccountKeysResponse{Version: next, Updated: true}, nil
}

func (c *fakeClient) GetAccountKeys(_ context.Context, req backendrpc.GetAccountKeysRequest) (backendrpc.GetAccountKeysResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	id := req.UserID
	if id == "" {
		id = c.user
	}
	cur, ok := c.s.accounts[id]
	if !ok {
		return backendrpc.GetAccountKeysResponse{}, nil
	}
	if id != c.user {
		cur.PrivateBundle = nil
	}
	return cur, nil
}

func (c *fakeClient) CreateInvite(_ context.Context, req backendrpc.CreateInviteRequest) (backendrpc.CreateInviteResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.invites[TokenHash(req.Token)] = &fakeInvite{owner: c.user, ws: req.Workspace, proof: req.OwnerProof}
	return backendrpc.CreateInviteResponse{ExpiresAt: time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339)}, nil
}

func (c *fakeClient) GetInvite(_ context.Context, req backendrpc.GetInviteRequest) (backendrpc.GetInviteResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	inv, ok := c.s.invites[TokenHash(req.Token)]
	if !ok {
		return backendrpc.GetInviteResponse{}, errors.New("not found")
	}
	owner := c.s.accounts[inv.owner]
	status := backendrpc.InviteStatusPending
	switch {
	case inv.revoked:
		status = backendrpc.InviteStatusRevoked
	case inv.completed:
		status = backendrpc.InviteStatusCompleted
	case inv.accepted != "":
		status = backendrpc.InviteStatusAccepted
	}
	return backendrpc.GetInviteResponse{OwnerUserID: inv.owner, OwnerUsername: c.s.users[inv.owner], Workspace: inv.ws,
		OwnerSignPublic: owner.SignPublic, OwnerKEMPublic: owner.KEMPublic, OwnerProof: inv.proof, Status: status}, nil
}

func (c *fakeClient) AcceptInvite(_ context.Context, req backendrpc.AcceptInviteRequest) (backendrpc.AcceptInviteResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	inv, ok := c.s.invites[TokenHash(req.Token)]
	if !ok || inv.revoked || inv.accepted != "" || inv.owner == c.user {
		return backendrpc.AcceptInviteResponse{}, errors.New("invite unavailable")
	}
	acct := c.s.accounts[c.user]
	if !bytes.Equal(acct.SignPublic, req.InviteeSignPublic) || !bytes.Equal(acct.KEMPublic, req.InviteeKEMPublic) {
		return backendrpc.AcceptInviteResponse{}, errors.New("keys do not match")
	}
	inv.accepted, inv.sign, inv.kem, inv.inviteeProof = c.user, req.InviteeSignPublic, req.InviteeKEMPublic, req.InviteeProof
	k := wsKey(inv.owner, inv.ws)
	c.s.members[k] = append(c.s.members[k], c.user)
	return backendrpc.AcceptInviteResponse{OwnerUserID: inv.owner, Workspace: inv.ws}, nil
}

func (c *fakeClient) ListPendingAcceptances(_ context.Context, req backendrpc.ListPendingAcceptancesRequest) (backendrpc.ListPendingAcceptancesResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	var out backendrpc.ListPendingAcceptancesResponse
	hashes := make([]string, 0, len(c.s.invites))
	for h := range c.s.invites {
		hashes = append(hashes, h)
	}
	sort.Strings(hashes)
	for _, h := range hashes {
		inv := c.s.invites[h]
		if inv.owner != c.user || inv.ws != req.Workspace || inv.accepted == "" || inv.completed || inv.revoked {
			continue
		}
		out.Items = append(out.Items, backendrpc.PendingAcceptance{TokenHash: h, MemberUserID: inv.accepted, MemberUsername: c.s.users[inv.accepted],
			InviteeSignPublic: inv.sign, InviteeKEMPublic: inv.kem, InviteeProof: inv.inviteeProof})
	}
	return out, nil
}

func (c *fakeClient) PutKeyWraps(_ context.Context, req backendrpc.PutKeyWrapsRequest) (backendrpc.PutKeyWrapsResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.putWraps++
	for _, w := range req.Wraps {
		if !c.isMember(c.user, req.Workspace) || (w.MemberUserID != c.user && !(&fakeClient{s: c.s, user: w.MemberUserID}).isMember(c.user, req.Workspace)) {
			return backendrpc.PutKeyWrapsResponse{}, errDenied
		}
		k := wrapKey(c.user, req.Workspace, w.MemberUserID)
		if c.s.wraps[k] == nil {
			c.s.wraps[k] = map[int64][]byte{}
		}
		c.s.wraps[k][w.KeyVersion] = w.Wrapped
	}
	if req.CompleteTokenHash != "" {
		inv, ok := c.s.invites[req.CompleteTokenHash]
		if !ok || inv.accepted == "" {
			return backendrpc.PutKeyWrapsResponse{}, errors.New("invite not accepted")
		}
		inv.completed = true
	}
	return backendrpc.PutKeyWrapsResponse{}, nil
}

func (c *fakeClient) GetMyKeyWraps(_ context.Context, req backendrpc.GetMyKeyWrapsRequest) (backendrpc.GetMyKeyWrapsResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.s.failGetWraps != nil {
		return backendrpc.GetMyKeyWrapsResponse{}, c.s.failGetWraps
	}
	owner := req.Owner
	if owner == "" {
		owner = c.user
	}
	if !c.isMember(owner, req.Workspace) {
		return backendrpc.GetMyKeyWrapsResponse{}, errDenied
	}
	m := c.s.wraps[wrapKey(owner, req.Workspace, c.user)]
	versions := make([]int64, 0, len(m))
	for v := range m {
		versions = append(versions, v)
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i] < versions[j] })
	out := backendrpc.GetMyKeyWrapsResponse{OwnerSignPublic: c.s.accounts[owner].SignPublic}
	for _, v := range versions {
		out.Wraps = append(out.Wraps, backendrpc.KeyWrap{KeyVersion: v, Wrapped: m[v], WrappedBy: owner})
	}
	return out, nil
}

func (c *fakeClient) ListMembers(_ context.Context, req backendrpc.ListMembersRequest) (backendrpc.ListMembersResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	owner := req.Owner
	if owner == "" {
		owner = c.user
	}
	if !c.isMember(owner, req.Workspace) {
		return backendrpc.ListMembersResponse{}, errDenied
	}
	var current int64
	for v := range c.s.wraps[wrapKey(owner, req.Workspace, owner)] {
		if v > current {
			current = v
		}
	}
	has := func(id string) bool {
		_, ok := c.s.wraps[wrapKey(owner, req.Workspace, id)][current]
		return current > 0 && ok
	}
	out := backendrpc.ListMembersResponse{Members: []backendrpc.WorkspaceMember{{UserID: owner, Username: c.s.users[owner], Role: backendrpc.WorkspaceRoleOwner, HasCurrentWrap: has(owner)}}}
	for _, m := range c.s.members[wsKey(owner, req.Workspace)] {
		out.Members = append(out.Members, backendrpc.WorkspaceMember{UserID: m, Username: c.s.users[m], Role: backendrpc.WorkspaceRoleEditor, HasCurrentWrap: has(m)})
	}
	return out, nil
}

func (c *fakeClient) RemoveMember(_ context.Context, req backendrpc.RemoveMemberRequest) (backendrpc.RemoveMemberResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	k := wsKey(c.user, req.Workspace)
	kept := c.s.members[k][:0]
	found := false
	for _, m := range c.s.members[k] {
		if m == req.MemberUserID {
			found = true
			continue
		}
		kept = append(kept, m)
	}
	if !found {
		return backendrpc.RemoveMemberResponse{}, fmt.Errorf("member not found")
	}
	c.s.members[k] = kept
	delete(c.s.wraps, wrapKey(c.user, req.Workspace, req.MemberUserID))
	return backendrpc.RemoveMemberResponse{}, nil
}

func (c *fakeClient) RevokeInvite(_ context.Context, req backendrpc.RevokeInviteRequest) (backendrpc.RevokeInviteResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	inv, ok := c.s.invites[req.TokenHash]
	if !ok || inv.owner != c.user {
		return backendrpc.RevokeInviteResponse{}, errors.New("not found")
	}
	inv.revoked = true
	return backendrpc.RevokeInviteResponse{}, nil
}

func (c *fakeClient) ListSharedWorkspaces(_ context.Context, _ backendrpc.ListSharedWorkspacesRequest) (backendrpc.ListSharedWorkspacesResponse, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	var out backendrpc.ListSharedWorkspacesResponse
	for k, ms := range c.s.members {
		for _, m := range ms {
			if m != c.user {
				continue
			}
			for _, inv := range c.s.invites {
				if wsKey(inv.owner, inv.ws) == k {
					out.Items = append(out.Items, backendrpc.SharedWorkspace{OwnerUserID: inv.owner, OwnerUsername: c.s.users[inv.owner], Workspace: inv.ws, Role: backendrpc.WorkspaceRoleEditor})
					break
				}
			}
		}
	}
	return out, nil
}

// xorSealer is a toy passcode box: it authenticates with a prefix so a wrong
// passcode fails to open, which is all the orchestration relies on.
type xorSealer struct{ pass string }

func (x xorSealer) Seal(plain []byte) ([]byte, error) {
	out := append([]byte("box:"+x.pass+":"), plain...)
	return out, nil
}

func (x xorSealer) Open(sealed []byte) ([]byte, error) {
	prefix := []byte("box:" + x.pass + ":")
	if !bytes.HasPrefix(sealed, prefix) {
		return nil, errors.New("wrong passcode")
	}
	return append([]byte(nil), sealed[len(prefix):]...), nil
}
