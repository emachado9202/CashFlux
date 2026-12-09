// SPDX-License-Identifier: MIT

package syncstate

// BlobSyncSupport is what this device has learned, during this session, about
// whether a server offers record-level (git-like) sync.
//
// It is deliberately three-valued. "Unknown" is the state at every start, and
// it must behave exactly like "Available" for anything that could overwrite
// data: the whole-copy (v1) path is the one that let a stale device publish
// its entire copy over everyone else's work, so it only runs once the server
// has actually told us it has nothing better.
type BlobSyncSupport int

const (
	// BlobSyncUnknown means no record-level sync call has answered yet.
	BlobSyncUnknown BlobSyncSupport = iota
	// BlobSyncAvailable means the server answered a record-level sync call.
	BlobSyncAvailable
	// BlobSyncMissing means the server answered "Unimplemented": an older
	// server that only stores whole copies.
	BlobSyncMissing
)

// WholeCopyAllowed reports whether whole-copy sync (upload, download, apply
// or reconcile of an entire dataset) may run for the active workspace.
//
// Only an older server that lacks record-level sync qualifies. A workspace
// shared with this account never does: it exists only in record-level sync.
func WholeCopyAllowed(support BlobSyncSupport, memberShared bool) bool {
	return support == BlobSyncMissing && !memberShared
}

// AcceptMissingBlobSync reports whether an "Unimplemented" answer may be
// taken as "this server is older and lacks record-level sync".
//
// A workspace this device has already synced record by record (appliedSeq >
// 0) cannot be on a server that never had record-level sync. That answer
// means the server was replaced or rolled back, and falling back to whole
// copies there would upload this device's copy as the new truth. It is
// refused; the caller reports the problem instead.
func AcceptMissingBlobSync(appliedSeq int64) bool {
	return appliedSeq <= 0
}

// HostedFirstOpenRoute is how a browser with no household of its own yet
// (the hosted first open) loads the account's data.
type HostedFirstOpenRoute int

const (
	// HostedOpenThroughEngine clones the household through record-level sync.
	HostedOpenThroughEngine HostedFirstOpenRoute = iota
	// HostedOpenAskPasscode asks for the App Lock passcode first: record-level
	// sync cannot read the household until it is known.
	HostedOpenAskPasscode
	// HostedOpenLegacyCopy loads the account's older whole copy once. It is
	// the only case where a whole copy is read while record-level sync works:
	// the record-level log is empty, so that older copy is the only place the
	// household exists, and this browser has nothing of its own to lose. The
	// loaded records are then sent as new records, never as deletions.
	HostedOpenLegacyCopy
	// HostedOpenWholeCopy is the older server path (no record-level sync).
	HostedOpenWholeCopy
	// HostedOpenHistoryLost loads and sends nothing: the record log once had
	// records and has none now, so the older whole copy may be stale. The
	// person opens the household on a device that has it instead.
	HostedOpenHistoryLost
)

// HostedFirstOpenProbe is what a cipher-free look at the server found.
type HostedFirstOpenProbe struct {
	// Support is the record-level sync capability the probe observed.
	Support BlobSyncSupport
	// HasRecords is true when the record-level log or snapshot holds anything.
	HasRecords bool
	// LostHistory is true when the record-level log once held records (its
	// head is past 0, or the server says it had records) though it holds
	// none now.
	LostHistory bool
	// CanRead is true when this device holds the passcode the household is
	// sealed with.
	CanRead bool
}

// DecideHostedFirstOpen picks the route for a hosted first open.
func DecideHostedFirstOpen(p HostedFirstOpenProbe) HostedFirstOpenRoute {
	switch {
	case p.Support == BlobSyncMissing:
		return HostedOpenWholeCopy
	case !p.HasRecords && p.LostHistory:
		return HostedOpenHistoryLost
	case !p.HasRecords:
		return HostedOpenLegacyCopy
	case !p.CanRead:
		return HostedOpenAskPasscode
	default:
		return HostedOpenThroughEngine
	}
}

// SampleDeviceRoute is what a device still showing the seeded sample does
// once it is connected to a server with record-level sync.
type SampleDeviceRoute int

const (
	// SampleStays keeps the sample and sends nothing.
	SampleStays SampleDeviceRoute = iota
	// SampleClonesServer replaces the sample with the server's records.
	SampleClonesServer
	// SampleTakesLegacyCopy replaces the sample with the account's older
	// whole copy, once, because the record-level log is still empty.
	SampleTakesLegacyCopy
)

// DecideSampleDevice picks the route for a device showing the sample. The
// sample is never uploaded: a device that has already synced record by record
// (appliedSeq > 0) and somehow shows the sample again stays as it is, since
// syncing it would send the sample's records as edits. A record log that lost
// its history is never seeded from the older whole copy either.
func DecideSampleDevice(appliedSeq int64, serverHasRecords, lostHistory bool) SampleDeviceRoute {
	switch {
	case appliedSeq > 0:
		return SampleStays
	case serverHasRecords:
		return SampleClonesServer
	case lostHistory:
		return SampleStays
	default:
		return SampleTakesLegacyCopy
	}
}
