// SPDX-License-Identifier: MIT

package backendrpc

// BlobSync method names identify the v2 service methods on the JSON gRPC wire.
const (
	MethodBlobSyncAppendChanges = "/cashflux.v2.BlobSync/AppendChanges"
	MethodBlobSyncListChanges   = "/cashflux.v2.BlobSync/ListChanges"
	MethodBlobSyncPutSnapshot   = "/cashflux.v2.BlobSync/PutSnapshot"
	MethodBlobSyncGetSnapshot   = "/cashflux.v2.BlobSync/GetSnapshot"
	MethodBlobSyncGetKeyring    = "/cashflux.v2.BlobSync/GetKeyring"
	MethodBlobSyncPutKeyring    = "/cashflux.v2.BlobSync/PutKeyring"
	MethodBlobSyncDelete        = "/cashflux.v2.BlobSync/DeleteWorkspace"
	MethodBlobSyncCreatePair    = "/cashflux.v2.BlobSync/CreatePairing"
	MethodBlobSyncClaimPair     = "/cashflux.v2.BlobSync/ClaimPairing"
	MethodBlobSyncWatch         = "/cashflux.v2.BlobSync/Watch"
)

// ClientProtocolRecordSync marks a request from a client that syncs record by
// record with head-checked appends. A workspace such a client has written to
// refuses whole-copy writes from older clients, which omit the marker.
const ClientProtocolRecordSync = 2

// ClientProtocolKeepsFields marks a record-sync client that never sends a
// field as removed just because its saved copy lacks it (an older build
// dropped a field it did not know, such as an account's bank link). Once such
// a client writes to a workspace, the server refuses record changes from
// clients below it: their pushes could unlink accounts on every device.
const ClientProtocolKeepsFields = 3

// ClientProtocolCurrent is the protocol this build speaks. Raise it (and list
// the field in syncengine's fieldsOlderBuildsDrop) whenever a synced record
// gains a field, so builds that would drop it can no longer push.
const ClientProtocolCurrent = ClientProtocolKeepsFields

// BlobChange carries one opaque encrypted change and its server-assigned sequence.
type BlobChange struct {
	ChangeID string `json:"changeId"`
	DeviceID string `json:"deviceId"`
	Blob     []byte `json:"blob"`
	Seq      int64  `json:"seq,omitempty"`
	// AuthorUserID is the account that appended the change. The server sets it
	// from the authenticated caller on ListChanges and ignores it on input.
	AuthorUserID string `json:"authorUserId,omitempty"`
}

// AppendChangesRequest appends one encrypted batch to a workspace log.
type AppendChangesRequest struct {
	Workspace string       `json:"workspace"`
	Changes   []BlobChange `json:"changes"`
	// Owner addresses a shared workspace by its owner; empty means the caller.
	Owner string `json:"owner,omitempty"`
	// ExpectedHead, when positive, makes the append conditional: the server
	// appends in the same transaction only if the workspace head still equals
	// it, and otherwise rejects with FailedPrecondition "head-moved: head=N".
	ExpectedHead int64 `json:"expectedHead,omitempty"`
	// RequireHead enforces the ExpectedHead check even when ExpectedHead is 0,
	// so a client can append only to a workspace that has no changes yet.
	RequireHead bool `json:"requireHead,omitempty"`
	// ClientProtocol is ClientProtocolRecordSync from a current client, and
	// absent (0) from an older one.
	ClientProtocol int `json:"clientProtocol,omitempty"`
}

// AppendChangesResponse returns the stable sequence for each requested change.
type AppendChangesResponse struct {
	Seqs []int64 `json:"seqs"`
}

// ListChangesRequest pages the change log after a sequence cursor.
type ListChangesRequest struct {
	Workspace string `json:"workspace"`
	Since     int64  `json:"since"`
	Limit     int    `json:"limit"`
	// Owner addresses a shared workspace by its owner; empty means the caller.
	Owner string `json:"owner,omitempty"`
	// ClientProtocol is ClientProtocolRecordSync from a current client.
	ClientProtocol int `json:"clientProtocol,omitempty"`
}

// ListChangesResponse returns changes and the current workspace head.
type ListChangesResponse struct {
	Changes []BlobChange `json:"changes"`
	Head    int64        `json:"head"`
	// SinceChangeID is the ID of the change stored at the requested Since
	// sequence, when Since > 0 and that change is still in the log. A client
	// compares it with the change it last applied there: a different ID (or
	// a head below Since) means the log was rolled back or restored.
	SinceChangeID string `json:"sinceChangeId,omitempty"`
	// HadRecords is true when the workspace's record log has ever held a
	// change, even if it holds none now. A log that had records and is empty
	// lost its history: a fresh device must not seed it from an older copy.
	HadRecords bool `json:"hadRecords,omitempty"`
}

// PutSnapshotRequest stores an opaque snapshot covering a log sequence.
type PutSnapshotRequest struct {
	Workspace string `json:"workspace"`
	CoversSeq int64  `json:"coversSeq"`
	Blob      []byte `json:"blob"`
	// Owner addresses a shared workspace by its owner; empty means the caller.
	Owner string `json:"owner,omitempty"`
	// ClientProtocol is ClientProtocolRecordSync from a current client.
	ClientProtocol int `json:"clientProtocol,omitempty"`
}

// PutSnapshotResponse reports whether the snapshot advanced the stored cursor.
type PutSnapshotResponse struct {
	Accepted bool `json:"accepted"`
}

// GetSnapshotRequest asks for the newest snapshot in a workspace.
type GetSnapshotRequest struct {
	Workspace string `json:"workspace"`
	// Owner addresses a shared workspace by its owner; empty means the caller.
	Owner string `json:"owner,omitempty"`
}

// GetSnapshotResponse contains the newest snapshot when one exists.
type GetSnapshotResponse struct {
	Found     bool   `json:"found"`
	CoversSeq int64  `json:"coversSeq"`
	Blob      []byte `json:"blob,omitempty"`
}

// GetKeyringRequest asks for a workspace's opaque wrapped-key blob.
type GetKeyringRequest struct {
	Workspace string `json:"workspace"`
	// Owner addresses a shared workspace by its owner; empty means the caller.
	Owner string `json:"owner,omitempty"`
}

// GetKeyringResponse returns the stored wrapped-key version when present.
type GetKeyringResponse struct {
	Found   bool   `json:"found"`
	Version int64  `json:"version"`
	Blob    []byte `json:"blob,omitempty"`
}

// PutKeyringRequest updates a wrapped-key blob with compare-and-swap.
type PutKeyringRequest struct {
	Workspace       string `json:"workspace"`
	ExpectedVersion int64  `json:"expectedVersion"`
	Blob            []byte `json:"blob"`
	// Owner addresses a shared workspace by its owner; empty means the caller.
	Owner string `json:"owner,omitempty"`
}

// PutKeyringResponse reports the observed version and whether it advanced.
type PutKeyringResponse struct {
	Version int64 `json:"version"`
	Updated bool  `json:"updated"`
}

// BlobSyncDeleteWorkspaceRequest tombstones a workspace log.
type BlobSyncDeleteWorkspaceRequest struct {
	Workspace string `json:"workspace"`
	// Owner addresses a shared workspace by its owner; empty means the caller.
	Owner string `json:"owner,omitempty"`
}

// BlobSyncDeleteWorkspaceResponse reports whether a tombstone was written.
type BlobSyncDeleteWorkspaceResponse struct {
	Deleted bool `json:"deleted"`
}

// CreatePairingRequest places an opaque device-pairing envelope in the relay.
type CreatePairingRequest struct {
	ID         string `json:"id"`
	Blob       []byte `json:"blob"`
	TTLSeconds int64  `json:"ttlSeconds"`
}

// CreatePairingResponse returns the relay's expiration time.
type CreatePairingResponse struct {
	ID        string `json:"id"`
	ExpiresAt string `json:"expiresAt"`
}

// ClaimPairingRequest consumes a relay envelope by its id.
type ClaimPairingRequest struct {
	ID string `json:"id"`
}

// ClaimPairingResponse contains the opaque relay envelope when found.
type ClaimPairingResponse struct {
	Found bool   `json:"found"`
	Blob  []byte `json:"blob,omitempty"`
}

// WatchRequest subscribes to a workspace head beginning at a cursor.
type WatchRequest struct {
	Workspace string `json:"workspace"`
	Since     int64  `json:"since"`
	// Owner addresses a shared workspace by its owner; empty means the caller.
	Owner string `json:"owner,omitempty"`
}

// WatchEvent announces a newer workspace head sequence.
type WatchEvent struct {
	Workspace string `json:"workspace"`
	Head      int64  `json:"head"`
}
