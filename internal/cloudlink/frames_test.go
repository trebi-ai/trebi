package cloudlink

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestContractFixtures decodes the published fixture files into the wire
// types. A field rename or tag drift fails here first.
func TestContractFixtures(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("testdata", "contract")

	var hello Hello
	mustDecode(t, dir, "hello.v1.json", &hello)
	if hello.V != ContractV || hello.Type != "hello" || len(hello.Caps) != 3 || hello.Caps[0] != CapMCP || hello.Caps[1] != CapMobile || hello.Caps[2] != CapShares {
		t.Errorf("hello = %+v", hello)
	}

	var beat Heartbeat
	mustDecodeStrict(t, dir, "heartbeat.v1.json", &beat)
	if beat.V != ContractV || beat.Type != "heartbeat" || beat.Capabilities == nil {
		t.Fatalf("heartbeat = %+v", beat)
	}
	if c := beat.Capabilities; c.OS == "" || c.Arch == "" || c.Version == "" || len(c.Harnesses) != 2 || len(c.Connectors) != 2 ||
		c.TimeZone != "America/Sao_Paulo" || c.Harnesses[1].State != "logged_out" || c.Connectors[0].Type != "slack" {
		t.Errorf("heartbeat capabilities = %+v", c)
	}

	var alert Alert
	mustDecode(t, dir, "alert.v1.json", &alert)
	if alert.V != ContractV || alert.Cursor != "7" || alert.Kind != "approval" || alert.MessageID == "" || alert.Summary == "" {
		t.Errorf("alert = %+v", alert)
	}

	var ack Ack
	mustDecode(t, dir, "ack.v1.json", &ack)
	if ack.V != ContractV || ack.Type != "ack" || ack.ID == "" {
		t.Errorf("ack = %+v", ack)
	}

	var relay RelayFrame
	mustDecode(t, dir, "relay-frame.v1.json", &relay)
	if relay.V != ContractV || relay.Type != "relay_frame" || relay.SID == "" || relay.Bytes == "" {
		t.Errorf("relay = %+v", relay)
	}

	var open RelayOpen
	mustDecodeStrict(t, dir, "relay-open.v1.json", &open)
	if open.V != ContractV || open.Type != "relay_open" || open.SID != relay.SID || open.ClientID == "" {
		t.Errorf("relay_open = %+v", open)
	}
	var closed RelayClose
	mustDecodeStrict(t, dir, "relay-close.v1.json", &closed)
	if closed.Type != "relay_close" || closed.SID != relay.SID || closed.Reason != "client_gone" {
		t.Errorf("relay_close = %+v", closed)
	}
	var revoked ClientRevoked
	mustDecodeStrict(t, dir, "client-revoked.v1.json", &revoked)
	if revoked.Type != "client_revoked" || revoked.ClientID != open.ClientID {
		t.Errorf("client_revoked = %+v", revoked)
	}
	var taken WorkspaceTaken
	mustDecodeStrict(t, dir, "workspace-taken.v1.json", &taken)
	if taken.V != ContractV || taken.Type != "workspace_taken" || taken.WorkspaceID == "" || taken.DeviceID == "" {
		t.Errorf("workspace_taken = %+v", taken)
	}
	var reqAlert Alert
	mustDecodeStrict(t, dir, "alert-request.v1.json", &reqAlert)
	if reqAlert.Kind != "request" || reqAlert.MessageID == "" {
		t.Errorf("alert request = %+v", reqAlert)
	}
	var clientAlert Alert
	mustDecodeStrict(t, dir, "alert-clients.v1.json", &clientAlert)
	if clientAlert.V != ContractV || clientAlert.Type != "alert" || clientAlert.Kind != "request" || clientAlert.MessageID == "" ||
		len(clientAlert.Clients) != 2 || clientAlert.Clients[0] != "01JA2B3C4D5E6F7G8H9J0K1CLT" || clientAlert.Silent {
		t.Errorf("alert with clients = %+v", clientAlert)
	}
	var silentAlert Alert
	mustDecodeStrict(t, dir, "alert-silent.v1.json", &silentAlert)
	if silentAlert.V != ContractV || silentAlert.Type != "alert" || !silentAlert.Silent || silentAlert.MessageID == "" ||
		len(silentAlert.Clients) != 1 || silentAlert.Summary == "" {
		t.Errorf("silent alert = %+v", silentAlert)
	}
	var actionAlert Alert
	mustDecodeStrict(t, dir, "alert-actions.v1.json", &actionAlert)
	if actionAlert.Kind != "approval" || !slices.Equal(actionAlert.Actions, []string{ActionApprove, ActionDeny}) ||
		len(actionAlert.Clients) != 1 || actionAlert.ApprovalID == "" || actionAlert.Badge == nil || *actionAlert.Badge != 3 {
		t.Errorf("alert with actions = %+v", actionAlert)
	}
	var answerAlert Alert
	mustDecodeStrict(t, dir, "alert-answer.v1.json", &answerAlert)
	if answerAlert.Kind != "answer" || answerAlert.Title == "" || answerAlert.ConversationID == "" || answerAlert.MessageID != "" ||
		answerAlert.Mail == nil || *answerAlert.Mail {
		t.Errorf("answer alert = %+v", answerAlert)
	}
	var chatAlert Alert
	mustDecodeStrict(t, dir, "alert-question-chat.v1.json", &chatAlert)
	if chatAlert.Kind != "approval" || chatAlert.MessageID == "" || chatAlert.ConversationID == "" || chatAlert.Subtitle == "" {
		t.Errorf("alert of a chat = %+v", chatAlert)
	}
	var withdraw AlertWithdraw
	mustDecodeStrict(t, dir, "alert-withdraw.v1.json", &withdraw)
	if withdraw.V != ContractV || withdraw.Type != "alert_withdraw" || withdraw.Cursor == "" || len(withdraw.Clients) != 1 ||
		withdraw.Path != "/chat/"+chatAlert.ConversationID {
		t.Errorf("alert_withdraw = %+v", withdraw)
	}
	var claimReq ClaimMintRequest
	mustDecodeStrict(t, dir, "claim-mint-request.v1.json", &claimReq)
	if claimReq.Uses != 1 || claimReq.TTLSeconds != 600 {
		t.Errorf("claim mint request = %+v", claimReq)
	}
	var claim Claim
	mustDecodeStrict(t, dir, "claim-mint-response.v1.json", &claim)
	if claim.Claim == "" || claim.ExpiresAt == "" {
		t.Errorf("claim = %+v", claim)
	}
	var phone map[string]json.RawMessage
	mustDecode(t, dir, "phone-api.v1.json", &phone)
	for _, k := range []string{"enroll_request", "peer_enroll_request", "enroll_response", "push_token_request", "error_response"} {
		if len(phone[k]) == 0 {
			t.Errorf("phone-api.v1.json missing %s", k)
		}
	}

	var peer PeerEnrollRequest
	if err := decodeStrict(phone["peer_enroll_request"], &peer); err != nil || peer.Claim == "" || peer.Name == "" {
		t.Errorf("peer_enroll_request = %+v %v", peer, err)
	}
	var enr Enrollment
	if err := decodeStrict(phone["enroll_response"], &enr); err != nil || enr.ClientID == "" || enr.Token == "" {
		t.Errorf("enroll_response = %+v %v", enr, err)
	}

	var ok HelloOK
	mustDecode(t, dir, "hello-ok.v1.json", &ok)
	if ok.V != ContractV || ok.Plan != "free" || ok.HeartbeatInterval != 60 || len(ok.Features) != 1 || ok.Features[0] != "watchdog" || ok.McpURL == "" {
		t.Errorf("hello_ok = %+v", ok)
	}

	var in Ingress
	mustDecode(t, dir, "ingress.v1.json", &in)
	if in.V != ContractV || in.Type != "ingress" || in.Kind != "email" || in.ID == "" {
		t.Errorf("ingress = %+v", in)
	}
	var payload map[string]any
	if err := json.Unmarshal(in.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["v"] != float64(1) || payload["in_reply_to"] == "" {
		t.Errorf("ingress payload = %+v", payload)
	}

	var ent Entitlement
	mustDecode(t, dir, "entitlement.v1.json", &ent)
	if ent.V != ContractV || ent.Plan != "pro_cloud" || len(ent.Features) != 6 || ent.Features[5] != "hosted_shares" {
		t.Errorf("entitlement = %+v", ent)
	}

	var hook WebhookIngress
	mustDecodeStrict(t, dir, "webhook-ingress.v1.json", &hook)
	if hook.V != ContractV || hook.HookID == "" || hook.Method != "POST" || hook.Path != "/stripe" || hook.Query != "source=test" || hook.Handshake || hook.Headers["stripe-signature"] == "" || hook.Body == "" {
		t.Errorf("webhook = %+v", hook)
	}

	var mint MintHookRequest
	mustDecodeStrict(t, dir, "hook-mint-request.v1.json", &mint)
	if mint.Label == "" || len(mint.Headers) != 3 || len(mint.Handshake) != 1 {
		t.Errorf("hook mint request = %+v", mint)
	}
	var minted Hook
	mustDecodeStrict(t, dir, "hook-mint-response.v1.json", &minted)
	if minted.ID == "" || minted.Token == "" || minted.URL == "" {
		t.Errorf("hook mint response = %+v", minted)
	}

	var mreq McpRequest
	mustDecode(t, dir, "mcp-request.v1.json", &mreq)
	if mreq.V != ContractV || mreq.Type != "mcp_request" || mreq.ID == "" || mreq.Client == "" || len(mreq.Scope) != 2 || mreq.Headers["content-type"] == "" || mreq.Body == "" {
		t.Errorf("mcp_request = %+v", mreq)
	}

	var mres McpResponse
	mustDecode(t, dir, "mcp-response.v1.json", &mres)
	if mres.V != ContractV || mres.Type != "mcp_response" || mres.ID != mreq.ID || mres.Status != 200 || mres.Body == "" {
		t.Errorf("mcp_response = %+v", mres)
	}

	var lret LoginReturn
	mustDecode(t, dir, "login-return.v1.json", &lret)
	if lret.V != ContractV || lret.Type != "login_return" || lret.ID == "" || lret.Code == "" || lret.Iss == "" || !strings.HasPrefix(lret.State, "01JA2B3C4D5E6F7G8H9J0K1DEV.") {
		t.Errorf("login_return = %+v", lret)
	}

	var lres LoginResult
	mustDecode(t, dir, "login-result.v1.json", &lres)
	if lres.V != ContractV || lres.Type != "login_result" || lres.ID != lret.ID || lres.Status != LoginDone || lres.Title == "" {
		t.Errorf("login_result = %+v", lres)
	}

	var scall ShareCall
	mustDecodeStrict(t, dir, "share-call.v1.json", &scall)
	if scall.V != ContractV || scall.Type != "share_call" || scall.ID == "" || scall.ShareID == "" || scall.ArtifactID == "" || scall.Version != 3 {
		t.Errorf("share_call = %+v", scall)
	}
	var sreq struct {
		V      string `json:"v"`
		Type   string `json:"type"`
		Method string `json:"method"`
	}
	if err := json.Unmarshal(scall.Call, &sreq); err != nil || sreq.V != "trebi-artifact/1" || sreq.Type != "request" || sreq.Method == "" {
		t.Errorf("share_call call = %s %v", scall.Call, err)
	}
	var sres ShareResult
	mustDecodeStrict(t, dir, "share-result.v1.json", &sres)
	if sres.V != ContractV || sres.Type != "share_result" || sres.ID != scall.ID || sres.Status != ShareOK || len(sres.Result) == 0 || sres.Error != nil {
		t.Errorf("share_result = %+v", sres)
	}

	var share ShareRequest
	mustDecodeStrict(t, dir, "share-request.v1.json", &share)
	if share.ArtifactID != scall.ArtifactID || share.Title == "" || share.Type == "" || len(share.Password) < 8 || share.Follow != "version" || share.Version != 3 ||
		share.Data != "copy" || len(share.Actions) != 1 || share.ExpiresAt == "" || share.Auth.Kind != "password" || len(share.Files) != 2 ||
		len(share.Datasets) != 1 || share.Datasets[0].Name == "" || share.Datasets[0].IndexPath != share.Files[1].Path || share.DataAt == "" {
		t.Errorf("share request = %+v", share)
	}
	for _, f := range share.Files {
		if f.Path == "" || len(f.SHA256) != 64 || f.MIME == "" || f.Size < 1 {
			t.Errorf("share file = %+v", f)
		}
	}
	var record ShareRecord
	mustDecodeStrict(t, dir, "share-record.v1.json", &record)
	if record.ID == "" || !strings.HasSuffix(record.URL, "/"+record.ID) || record.PasswordVersion != 1 || record.ExpiresAt != share.ExpiresAt {
		t.Errorf("share record = %+v", record)
	}
	var missingErr struct {
		Error ShareMissingBody `json:"error"`
	}
	mustDecodeStrict(t, dir, "share-missing-error.v1.json", &missingErr)
	if missingErr.Error.Code != CodeMissingBlobs || missingErr.Error.Message == "" || len(missingErr.Error.Missing) != 1 || missingErr.Error.Missing[0] != share.Files[1].SHA256 {
		t.Errorf("share missing error = %+v", missingErr)
	}
	var check ShareBlobsRequest
	mustDecodeStrict(t, dir, "share-blobs-check-request.v1.json", &check)
	if len(check.SHAs) != 2 || check.SHAs[0] != share.Files[0].SHA256 || check.SHAs[1] != share.Files[1].SHA256 {
		t.Errorf("share blobs check request = %+v", check)
	}
	var checked ShareBlobsResponse
	mustDecodeStrict(t, dir, "share-blobs-check-response.v1.json", &checked)
	if len(checked.Missing) != 1 || checked.Missing[0] != check.SHAs[1] {
		t.Errorf("share blobs check response = %+v", checked)
	}

	var runtimeReq ShareRuntimeRequest
	mustDecodeStrict(t, dir, "share-runtime-request.v1.json", &runtimeReq)
	if runtimeReq.Version != "1.0.0" || len(runtimeReq.Files) != 2 || runtimeReq.Files[1].Encoding != "gzip" || runtimeReq.Files[1].RawSHA256 == "" || !runtimeReq.Files[1].Immutable {
		t.Errorf("share runtime request = %+v", runtimeReq)
	}
	var runtimeRes ShareRuntimeResponse
	mustDecodeStrict(t, dir, "share-runtime-response.v1.json", &runtimeRes)
	if runtimeRes.Version != runtimeReq.Version || !runtimeRes.Updated {
		t.Errorf("share runtime response = %+v", runtimeRes)
	}

	var auths []ShareAuth
	mustDecodeStrict(t, dir, "share-auth.v1.json", &auths)
	if len(auths) != 3 || auths[0] != (ShareAuth{Kind: ShareAuthNone}) || auths[1] != (ShareAuth{Kind: ShareAuthPassword}) ||
		auths[2].Kind != ShareAuthSaved || len(auths[2].PasswordID) != 24 {
		t.Errorf("share auth = %+v", auths)
	}
	var pwReq SharePasswordRequest
	mustDecodeStrict(t, dir, "share-password-request.v1.json", &pwReq)
	if len(pwReq.Password) < 8 {
		t.Errorf("share password request = %+v", pwReq)
	}
	var pwRec SharePasswordRecord
	mustDecodeStrict(t, dir, "share-password-record.v1.json", &pwRec)
	if pwRec.ID != auths[2].PasswordID || pwRec.PasswordVersion != 2 || len(pwRec.Shares) != 1 || pwRec.Shares[0].ID != record.ID || pwRec.Shares[0].PasswordVersion != 3 {
		t.Errorf("share password record = %+v", pwRec)
	}

	var roster Roster
	mustDecodeStrict(t, dir, "machines-response.v1.json", &roster)
	if roster.Limit < 1 || len(roster.Machines) != 2 {
		t.Fatalf("roster = %+v", roster)
	}
	if m := roster.Machines[0]; m.DeviceID == "" || !m.Online || m.LastSeen == nil || m.Role != "owner" || m.Capabilities == nil ||
		m.Capabilities.OS == "" || m.Capabilities.TimeZone != "America/Sao_Paulo" || len(m.Capabilities.Harnesses) != 1 || len(m.Workspaces) != 1 || m.Workspaces[0].Handle == "" {
		t.Errorf("roster machine = %+v", m)
	}
	if m := roster.Machines[1]; m.Online || m.LastSeen != nil || m.Capabilities != nil || m.Workspaces == nil {
		t.Errorf("offline roster machine = %+v", m)
	}
	var index WorkspaceIndex
	mustDecodeStrict(t, dir, "workspace-index-request.v1.json", &index)
	if len(index.Workspaces) != 2 || index.Workspaces[0].ID == "" || index.Workspaces[0].Name == "" {
		t.Errorf("workspace index = %+v", index)
	}
	var limitErr struct {
		Error APIError `json:"error"`
	}
	mustDecodeStrict(t, dir, "machine-limit-error.v1.json", &limitErr)
	if limitErr.Error.Code != CodeMachineLimit || limitErr.Error.Message == "" {
		t.Errorf("machine limit error = %+v", limitErr)
	}

	var moveReq WorkspaceMoveRequest
	mustDecodeStrict(t, dir, "workspace-move-request.v1.json", &moveReq)
	if moveReq.DeviceID == "" || len(moveReq.Hooks) != 1 {
		t.Errorf("workspace move request = %+v", moveReq)
	}
	var moveRes WorkspaceMoveResult
	mustDecodeStrict(t, dir, "workspace-move-response.v1.json", &moveRes)
	if moveRes.WorkspaceID == "" || moveRes.DeviceID != moveReq.DeviceID || moveRes.Index != 1 {
		t.Errorf("workspace move response = %+v", moveRes)
	}
	var moveErr struct {
		Error APIError `json:"error"`
	}
	mustDecodeStrict(t, dir, "workspace-move-error.v1.json", &moveErr)
	if moveErr.Error.Code != CodeNotOwner || moveErr.Error.Message == "" {
		t.Errorf("workspace move error = %+v", moveErr)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "CONTRACT.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, needle := range []string{"workspace-move-request.v1.json", "workspace-move-response.v1.json", "workspace-move-error.v1.json", "X-Trebi-Device", "X-Trebi-Signature", "webhook-ingress.v1.json", "hook-handshake.v1.json", "hook-mint-request.v1.json", "ingress-message.v1.json", "mcp-request.v1.json", "mcp-response.v1.json", "login-return.v1.json", "login-result.v1.json", "relay-open.v1.json", "relay-close.v1.json", "client-revoked.v1.json", "claim-mint-request.v1.json", "phone-api.v1.json", "machines-response.v1.json", "workspace-index-request.v1.json", "machine-limit-error.v1.json", "time_zone", "4409", "4410", "share-call.v1.json", "share-result.v1.json", "share-request.v1.json", "share-record.v1.json", "share-missing-error.v1.json", "share-blobs-check-request.v1.json", "share-blobs-check-response.v1.json", "share-runtime-request.v1.json", "share-runtime-response.v1.json", "share-session.v1.json", "share-auth.v1.json", "share-password-request.v1.json", "share-password-record.v1.json", "share-saved-session.v1.json", "/v1/shares/passwords", "in_use", "unknown_password", "X-Robots-Tag", "runtime_unverified", "hosted_shares", "never decodes, logs, or stores", "alert-clients.v1.json", "alert-request.v1.json", "alert-answer.v1.json", "alert-question-chat.v1.json", "alert-withdraw.v1.json"} {
		if !strings.Contains(text, needle) {
			t.Errorf("CONTRACT.md missing %s", needle)
		}
	}
}

// TestDecodeFrameRoundTrip runs every contract frame through the read
// loop's decode step: encode a frame, decode it, and require the same
// values back. Kind webhook rides as the ingress payload. A field, tag,
// or type-drift on either side of the wire fails here.
func TestDecodeFrameRoundTrip(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("testdata", "contract")

	var hook WebhookIngress
	mustDecode(t, dir, "webhook-ingress.v1.json", &hook)
	hookPayload, err := json.Marshal(hook)
	if err != nil {
		t.Fatal(err)
	}

	var emailIngress Ingress
	mustDecode(t, dir, "ingress.v1.json", &emailIngress)
	var hookIngress Ingress
	mustDecode(t, dir, "ingress.v1.json", &hookIngress)
	hookIngress.ID = "01J8Y7ZQ5W8K3N6P9R2T4V6X8Y0"
	hookIngress.Kind = "webhook"
	hookIngress.Payload = hookPayload

	var hello Hello
	mustDecode(t, dir, "hello.v1.json", &hello)
	var beat Heartbeat
	mustDecode(t, dir, "heartbeat.v1.json", &beat)
	var alert Alert
	mustDecode(t, dir, "alert.v1.json", &alert)
	var ack Ack
	mustDecode(t, dir, "ack.v1.json", &ack)
	var relay RelayFrame
	mustDecode(t, dir, "relay-frame.v1.json", &relay)
	var ok HelloOK
	mustDecode(t, dir, "hello-ok.v1.json", &ok)
	var ent Entitlement
	mustDecode(t, dir, "entitlement.v1.json", &ent)
	var mreq McpRequest
	mustDecode(t, dir, "mcp-request.v1.json", &mreq)
	var mres McpResponse
	mustDecode(t, dir, "mcp-response.v1.json", &mres)
	var open RelayOpen
	mustDecode(t, dir, "relay-open.v1.json", &open)
	var closed RelayClose
	mustDecode(t, dir, "relay-close.v1.json", &closed)
	var revoked ClientRevoked
	mustDecode(t, dir, "client-revoked.v1.json", &revoked)
	var taken WorkspaceTaken
	mustDecode(t, dir, "workspace-taken.v1.json", &taken)
	var reqAlert Alert
	mustDecode(t, dir, "alert-request.v1.json", &reqAlert)
	var clientAlert Alert
	mustDecode(t, dir, "alert-clients.v1.json", &clientAlert)
	var withdraw AlertWithdraw
	mustDecode(t, dir, "alert-withdraw.v1.json", &withdraw)
	var lret LoginReturn
	mustDecode(t, dir, "login-return.v1.json", &lret)
	var lres LoginResult
	mustDecode(t, dir, "login-result.v1.json", &lres)
	var scall ShareCall
	mustDecode(t, dir, "share-call.v1.json", &scall)
	var sres ShareResult
	mustDecode(t, dir, "share-result.v1.json", &sres)
	refused := ShareResult{V: ContractV, Type: "share_result", ID: scall.ID, Status: ShareRefused, Error: &ShareError{Code: "off", Message: "Sharing is off."}}

	for _, tc := range []struct {
		name string
		typ  string
		want any
	}{
		{"hello", "hello", hello},
		{"heartbeat", "heartbeat", beat},
		{"alert", "alert", alert},
		{"ack", "ack", ack},
		{"relay_frame", "relay_frame", relay},
		{"relay_open", "relay_open", open},
		{"relay_close", "relay_close", closed},
		{"client_revoked", "client_revoked", revoked},
		{"workspace_taken", "workspace_taken", taken},
		{"alert/request", "alert", reqAlert},
		{"alert/clients", "alert", clientAlert},
		{"alert_withdraw", "alert_withdraw", withdraw},
		{"hello_ok", "hello_ok", ok},
		{"entitlement", "entitlement", ent},
		{"mcp_request", "mcp_request", mreq},
		{"mcp_response", "mcp_response", mres},
		{"login_return", "login_return", lret},
		{"login_result", "login_result", lres},
		{"share_call", "share_call", scall},
		{"share_result", "share_result", sres},
		{"share_result/refused", "share_result", refused},
		{"ingress/email", "ingress", emailIngress},
		{"ingress/webhook", "ingress", hookIngress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			got, typ, err := decodeFrame(raw)
			if err != nil {
				t.Fatalf("decodeFrame: %v", err)
			}
			if typ != tc.typ {
				t.Fatalf("type = %q, want %q", typ, tc.typ)
			}
			wantJSON, _ := json.Marshal(tc.want)
			gotJSON, _ := json.Marshal(got)
			if string(gotJSON) != string(wantJSON) {
				t.Fatalf("round trip mismatch:\n got %s\nwant %s", gotJSON, wantJSON)
			}
		})
	}

	// An unknown type decodes to nothing and is named for the counter.
	got, typ, err := decodeFrame([]byte(`{"v":1,"type":"mystery"}`))
	if err != nil || got != nil || typ != "mystery" {
		t.Fatalf("unknown frame = (%v, %q, %v), want (nil, mystery, nil)", got, typ, err)
	}
	if _, _, err := decodeFrame([]byte(`not json`)); err == nil {
		t.Fatal("malformed frame decoded without error")
	}
}

func mustDecode(t *testing.T, dir, name string, dest any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func mustDecodeStrict(t *testing.T, dir, name string, dest any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := decodeStrict(raw, dest); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func decodeStrict(raw []byte, dest any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dest)
}
