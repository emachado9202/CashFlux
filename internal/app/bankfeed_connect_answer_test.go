// SPDX-License-Identifier: MIT

package app

import (
	"errors"
	"reflect"
	"testing"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
)

func TestBankConnectAnswerFor(t *testing.T) {
	start := backendrpc.StartBankLinkResponse{LinkToken: "link-sandbox-1", SessionID: "sess_1"}
	success := bankConnectReply{Kind: "success", PublicToken: " public-sandbox-1 ", Institution: " Chase ", InstitutionID: "ins_3"}
	cases := []struct {
		name    string
		reply   bankConnectReply
		repair  bool
		want    bankConnectAnswer
		wantErr error
	}{
		{name: "a new connection sends the public token", reply: success,
			want: bankConnectAnswer{Link: backendrpc.CompleteBankLinkRequest{SessionID: "sess_1", PublicToken: "public-sandbox-1", Institution: "Chase", InstitutionID: "ins_3"}}},
		{name: "a repair never sends a public token", reply: success, repair: true,
			want: bankConnectAnswer{Link: backendrpc.CompleteBankLinkRequest{SessionID: "sess_1", Institution: "Chase", InstitutionID: "ins_3"}}},
		{name: "a repair succeeds without one", reply: bankConnectReply{Kind: "success"}, repair: true,
			want: bankConnectAnswer{Link: backendrpc.CompleteBankLinkRequest{SessionID: "sess_1"}}},
		{name: "a new connection without a token fails", reply: bankConnectReply{Kind: "success", Institution: "Chase"}, wantErr: errBankConnectNoToken},
		{name: "cancel", reply: bankConnectReply{Kind: "cancel"}, want: bankConnectAnswer{Cancelled: true}},
		{name: "failure", reply: bankConnectReply{Kind: "failure", ErrorCode: "INVALID_CREDENTIALS"}, wantErr: errBankConnectFailed},
		{name: "anything else is a failure", reply: bankConnectReply{Kind: "surprise"}, wantErr: errBankConnectFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := bankConnectAnswerFor(start, c.reply, c.repair)
			if !errors.Is(err, c.wantErr) || !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v, %v; want %+v, %v", got, err, c.want, c.wantErr)
			}
		})
	}
}
