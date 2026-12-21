package main

import (
	"net/http"
	"time"

	proto "muse/internal/protocol"
)

// Temporary strangler bridge delegating root package protocol helpers to
// muse/internal/protocol until all callers migrate.

type (
	gateway        = proto.Gateway
	gatewayEvent   = proto.GatewayEvent
	gatewayError   = proto.GatewayError
	serviceFrame   = proto.ServiceFrame
	approval       = proto.Approval
	approvalOption = proto.ApprovalOption
	sessionInfo    = proto.SessionInfo
	authError      = proto.AuthError
)

func eventPayload(e map[string]any) map[string]any     { return proto.EventPayload(e) }
func eventSeq(e map[string]any) int64                  { return proto.EventSeq(e) }
func eventMessageID(e map[string]any) string           { return proto.EventMessageID(e) }
func strField(m map[string]any, k string) string       { return proto.StrField(m, k) }
func boolField(m map[string]any, k string) bool        { return proto.BoolField(m, k) }
func firstStringField(m map[string]any, k ...string) string {
	return proto.FirstStringField(m, k...)
}

func parseGatewayEvent(line []byte) (gatewayEvent, bool) { return proto.ParseGatewayEvent(line) }
func parseApprovals(d map[string]any, nowMs int64) []approval {
	return proto.ParseApprovals(d, nowMs)
}
func parseCookies(text string) (string, error)    { return proto.ParseCookies(text) }
func loadCookiesFile(path string) (string, error) { return proto.LoadCookiesFile(path) }
func chromeHTTPClient() *http.Client              { return proto.ChromeHTTPClient() }
func fetchSessionInfo(client *http.Client, cookies string) (sessionInfo, error) {
	return proto.FetchSessionInfo(client, cookies)
}
func connectGateway(cookies, vmID string) (*gateway, error) {
	return proto.ConnectGateway(cookies, vmID)
}
func browserLogin(browserFlag string, timeout time.Duration) error {
	return proto.BrowserLogin(browserFlag, timeout)
}
