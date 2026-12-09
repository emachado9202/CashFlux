// SPDX-License-Identifier: MIT

package syncstate

import "testing"

func TestWholeCopyAllowedOnlyForAServerWithoutRecordSync(t *testing.T) {
	cases := []struct {
		name    string
		support BlobSyncSupport
		member  bool
		want    bool
	}{
		{"nothing known yet", BlobSyncUnknown, false, false},
		{"record sync answered", BlobSyncAvailable, false, false},
		{"older server", BlobSyncMissing, false, true},
		{"shared workspace on an older server", BlobSyncMissing, true, false},
		{"shared workspace, unknown", BlobSyncUnknown, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := WholeCopyAllowed(tc.support, tc.member); got != tc.want {
				t.Fatalf("WholeCopyAllowed(%v, %v) = %v, want %v", tc.support, tc.member, got, tc.want)
			}
		})
	}
}

func TestAcceptMissingBlobSyncRefusesAWorkspaceAlreadySyncedByRecord(t *testing.T) {
	cases := []struct {
		applied int64
		want    bool
	}{{0, true}, {-1, true}, {1, false}, {420, false}}
	for _, tc := range cases {
		if got := AcceptMissingBlobSync(tc.applied); got != tc.want {
			t.Fatalf("AcceptMissingBlobSync(%d) = %v, want %v", tc.applied, got, tc.want)
		}
	}
}

func TestDecideHostedFirstOpen(t *testing.T) {
	cases := []struct {
		name  string
		probe HostedFirstOpenProbe
		want  HostedFirstOpenRoute
	}{
		{"older server", HostedFirstOpenProbe{Support: BlobSyncMissing, HasRecords: true, CanRead: true}, HostedOpenWholeCopy},
		{"empty record log", HostedFirstOpenProbe{Support: BlobSyncAvailable}, HostedOpenLegacyCopy},
		{"records, passcode unknown", HostedFirstOpenProbe{Support: BlobSyncAvailable, HasRecords: true}, HostedOpenAskPasscode},
		{"records, readable", HostedFirstOpenProbe{Support: BlobSyncAvailable, HasRecords: true, CanRead: true}, HostedOpenThroughEngine},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecideHostedFirstOpen(tc.probe); got != tc.want {
				t.Fatalf("DecideHostedFirstOpen(%+v) = %v, want %v", tc.probe, got, tc.want)
			}
		})
	}
}
