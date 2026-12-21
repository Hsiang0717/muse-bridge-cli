package main

import (
	"io"
	"time"

	sess "muse/internal/session"
)

// Temporary strangler bridge wiring root package callbacks and thin aliases
// to muse/internal/session until all callers migrate.

func init() {
	sess.OnPrepareImageLines = prepareImageLines
}

type (
	session           = sess.Session
	syncMessage       = sess.SyncMessage
	deltaEvent        = sess.DeltaEvent
	gatewaySender     = sess.GatewaySender
	agentsFile        = sess.AgentsFile
	agentSkill        = sess.AgentSkill
	skillRoot         = sess.SkillRoot
	displayWidget     = sess.DisplayWidget
	sanitizeInfo      = sess.SanitizeInfo
	hcAgent           = sess.HCAgent
	hcStatus          = sess.HCStatus
	statusReporter    = sess.StatusReporter
	historyAttachment = sess.HistoryAttachment
	presentationImage = sess.PresentationImage
)

const (
	viaHCMarker            = sess.ViaHCMarker
	agentsCapBytes         = sess.AgentsCapBytes
	maxInlineImageBytes    = sess.MaxInlineImageBytes
	maxInlineFileBytes     = sess.MaxInlineFileBytes
	maxTotalInlineBytes    = sess.MaxTotalInlineBytes
	maxUploadFileBytes     = sess.MaxUploadFileBytes
	fsWriteChunkBytes      = sess.FSWriteChunkBytes
	unmatchedWidgetSummary = sess.UnmatchedWidgetSummary
	internalMarkerSummary  = sess.InternalMarkerSummary
)

// Connection & Sender
func loadCookiesOrErr() (string, error)         { return sess.LoadCookiesOrErr() }
func connect() (*gateway, config, error)        { return sess.Connect() }
func isSessionNotFound(err error) bool          { return sess.IsSessionNotFound(err) }

// Sessions & Chat
func parseSessions(d map[string]any) []session                 { return sess.ParseSessions(d) }
func listSessions(gw *gateway) ([]session, error)              { return sess.ListSessions(gw) }
func findSession(list []session, query string) (session, bool) { return sess.FindSession(list, query) }
func eventText(e map[string]any) string                  { return sess.EventText(e) }
func eventSource(e map[string]any) string                { return sess.EventSource(e) }
func isReply(e map[string]any, baseline int64) bool      { return sess.IsReply(e, baseline) }
func parseDelta(line []byte) deltaEvent                  { return sess.ParseDelta(line) }
func partialReply(events []map[string]any, baseline int64) string {
	return sess.PartialReply(events, baseline)
}
func mergeDelta(accumulated, chunk string) string        { return sess.MergeDelta(accumulated, chunk) }
func syncMessages(events []map[string]any) []syncMessage { return sess.SyncMessages(events) }
func dedupeSync(msgs []syncMessage, seen map[string]bool) []syncMessage {
	return sess.DedupeSync(msgs, seen)
}
func outgoingMessage(text string, viaHC bool) string { return sess.OutgoingMessage(text, viaHC) }
func stripMessageMarkers(text string) (string, bool) { return sess.StripMessageMarkers(text) }
func stripMessageMarkersInfo(text string) (string, bool, int) {
	return sess.StripMessageMarkersInfo(text)
}

// Attachments & Media
func humanBytes(n int64) string { return sess.HumanBytes(n) }
func resolveAttachmentPath(path, baseDir string) string {
	return sess.ResolveAttachmentPath(path, baseDir)
}
func validateAttachmentPath(path, baseDir string) (string, interface{ Size() int64 }, error) {
	return sess.ValidateAttachmentPath(path, baseDir)
}
func detectAttachmentMIME(path string, data []byte) (string, bool) {
	return sess.DetectAttachmentMIME(path, data)
}
func shouldAutoUploadMention(path, baseDir string) bool {
	return sess.ShouldAutoUploadMention(path, baseDir)
}
func workspaceUploadPath(filename string) string { return sess.WorkspaceUploadPath(filename) }
func uploadFileChunks(filename string, data []byte, writeChunk func(params map[string]any) error) (string, error) {
	return sess.UploadFileChunks(filename, data, writeChunk)
}
func prepareChatItems(text string, attachPaths []string, baseDir string, uploadFn func(filename string, data []byte) (string, error)) ([]map[string]any, error) {
	return sess.PrepareChatItems(text, attachPaths, baseDir, uploadFn)
}
func extractMentionPaths(text string) []string { return sess.ExtractMentionPaths(text) }
func collectAutoUploadMentions(text, baseDir string) ([]string, []string) {
	return sess.CollectAutoUploadMentions(text, baseDir)
}
func parseHistoryAttachments(e map[string]any) []historyAttachment {
	return sess.ParseHistoryAttachments(e)
}
func attachmentLines(atts []historyAttachment) []string { return sess.AttachmentLines(atts) }
func parsePresentationImages(e map[string]any) []presentationImage {
	return sess.ParsePresentationImages(e)
}
func presentationFallbackLines(e map[string]any) []string {
	return sess.PresentationFallbackLines(e)
}

// AGENTS.md & Skills & Notify Identity
func discoverAgentsFiles(project, home string, mentionPaths []string) []agentsFile {
	return sess.DiscoverAgentsFiles(project, home, mentionPaths)
}
func agentsFingerprint(files []agentsFile) string          { return sess.AgentsFingerprint(files) }
func agentsBlock(files []agentsFile) string                { return sess.AgentsBlock(files) }
func stripAgentsBlockInfo(text string) (string, int)       { return sess.StripAgentsBlockInfo(text) }
func stripAgentsBlock(text string) string                  { return sess.StripAgentsBlock(text) }
func agentsLoadedIndicator(count int) string               { return sess.AgentsLoadedIndicator(count) }
func agentsInjectedFingerprint(sessionID string) string    { return sess.AgentsInjectedFingerprint(sessionID) }
func markAgentsInjected(sessionID, fingerprint string)     { sess.MarkAgentsInjected(sessionID, fingerprint) }
func clearAgentsInjected(sessionID string)                 { sess.ClearAgentsInjected(sessionID) }
func mentionPathsIn(text string) []string                  { return sess.MentionPathsIn(text) }
func agentsInjection(sessionID, project, home, text string) (string, string) {
	return sess.AgentsInjection(sessionID, project, home, text)
}
func agentsStatusLines(project, home string) []string { return sess.AgentsStatusLines(project, home) }
func agentsWelcomeText(project, home string) string   { return sess.AgentsWelcomeText(project, home) }

func skillRoots(project, home string) []skillRoot      { return sess.SkillRoots(project, home) }
func discoverSkills(project, home string) []agentSkill { return sess.DiscoverSkills(project, home) }
func loadSkill(path, folder, source string) (agentSkill, error) {
	return sess.LoadSkill(path, folder, source)
}
func normalizeSkillName(s string) string { return sess.NormalizeSkillName(s) }
func parseFrontmatter(text string) (map[string]string, string) {
	return sess.ParseFrontmatter(text)
}
func findSkill(skills []agentSkill, name string) (agentSkill, bool) {
	return sess.FindSkill(skills, name)
}
func buildSkillMessage(sk agentSkill, args string) string { return sess.BuildSkillMessage(sk, args) }

func notifySessionValue(sessionID string) string   { return sess.NotifySessionValue(sessionID) }
func sessionIdentityBlock(sessionID string) string { return sess.SessionIdentityBlock(sessionID) }
func stripSessionIdentityBlocks(text string) string {
	return sess.StripSessionIdentityBlocks(text)
}
func notifyWarningFor(notify bool, notifySession string) string {
	return sess.NotifyWarningFor(notify, notifySession)
}

// Sanitize & Dedupe & HC
func firstLine(text string) string                        { return sess.FirstLine(text) }
func parseEventWidgets(e map[string]any) []displayWidget  { return sess.ParseEventWidgets(e) }
func optionWidget(widgets []displayWidget) *displayWidget { return sess.OptionWidget(widgets) }
func widgetSummary(w displayWidget) string                { return sess.WidgetSummary(w) }
func extractHCFrom(text string) string                    { return sess.ExtractHCFrom(text) }
func sanitizeDisplayText(text string) string              { return sess.SanitizeDisplayText(text) }
func sanitizeDisplay(text string, widgets []displayWidget) (string, sanitizeInfo) {
	return sess.SanitizeDisplay(text, widgets)
}
func sanitizeStreamingText(text string) string { return sess.SanitizeStreamingText(text) }
func containsInternalMarker(text string) bool  { return sess.ContainsInternalMarker(text) }
func normalizeForDedupe(text string) string    { return sess.NormalizeForDedupe(text) }
func contentFingerprint(role, text string) string {
	return sess.ContentFingerprint(role, text)
}

func setHCSentPathOverride(path string) string { return sess.SetHCSentPathOverride(path) }
func recordHCSent(text string)                 { sess.RecordHCSent(text) }
func hcSentSender(text string) (string, bool)  { return sess.HCSentSender(text) }
func wasSentViaHC(text string) bool            { return sess.WasSentViaHC(text) }

func agentsSummary(agents []hcAgent) string       { return sess.AgentsSummary(agents) }
func parseHCList(out []byte) (hcStatus, error)    { return sess.ParseHCList(out) }
func detectHCStatus() hcStatus                    { return sess.DetectHCStatus() }
func osc7501Sequence(state, kind string) string   { return sess.OSC7501Sequence(state, kind) }
func newStatusReporter(w io.Writer) *statusReporter { return sess.NewStatusReporter(w) }
func reportHerdrStatus(state, kind string)        { sess.ReportHerdrStatus(state, kind) }
func museTerminalID() string                      { return sess.MuseTerminalID() }
func hcEnv(base []string, id string) []string     { return sess.HCEnv(base, id) }
func parseHCSendTarget(argv []string) string      { return sess.ParseHCSendTarget(argv) }
func formatHCForeground(getJSON []byte) string    { return sess.FormatHCForeground(getJSON) }
func hcTargetInfo(target string, env []string) string {
	return sess.HCTargetInfo(target, env)
}

// Probes & CLI helpers
func cmdProbeSubscribe(args []string) int { return sess.CmdProbeSubscribe(args) }
func cmdProbeHistory(args []string) int   { return sess.CmdProbeHistory(args) }
func sendAndWait(gw *gateway, nodeID, text string, wait time.Duration) (string, error) {
	return sess.SendAndWait(gw, nodeID, text, wait)
}
func history(gw *gateway, limit int) ([]map[string]any, error) {
	return sess.History(gw, limit)
}
