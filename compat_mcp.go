package main

import (
	"time"

	"muse/internal/mcp"
)

// Temporary strangler bridge delegating root package MCP/daemon/update/diff
// helpers to muse/internal/mcp until all callers migrate.

type (
	fileMCPState      = mcp.FileMCPState
	fileMCPInfo       = mcp.FileMCPInfo
	diffEntry         = mcp.DiffEntry
	persistedJobStore = mcp.PersistedJobStore
	persistedJob      = mcp.PersistedJob
)

const (
	diffLogName      = mcp.DiffLogName
	jobStoreFileName = mcp.JobStoreFileName
	jobStoreVersion  = mcp.JobStoreVersion
	restartHelperArg = mcp.RestartHelperArg
)

// Serve & state
func getFileMCPState() fileMCPState            { return mcp.GetFileMCPState() }
func setFileMCPState(st fileMCPState)          { mcp.SetFileMCPState(st) }
func fileMCPStatusText(detailed bool) string   { return mcp.FileMCPStatusText(detailed) }
func setServeRoot(path string)                 { mcp.SetServeRoot(path) }
func syncServeRoot(path string)                { mcp.SyncServeRoot(path) }
func getServeRoot() string                     { return mcp.GetServeRoot() }
func getServeToken() string                    { return mcp.GetServeToken() }
func setServeToken(tok string)                 { mcp.SetServeToken(tok) }
func startFileMCP(rootDir string) (*fileMCPInfo, error) {
	return mcp.StartFileMCP(rootDir)
}
func stopFileMCP()                  { mcp.StopFileMCP() }
func fileMCPStopChan() <-chan struct{} { return mcp.FileMCPStopChan() }
func auditTarget(args map[string]any) string { return mcp.AuditTarget(args) }

// Daemon & tools
func currentExePath() string { return mcp.CurrentExePath() }
func ensureFileMCPDaemon(rootDir string) (*fileMCPInfo, error) {
	return mcp.EnsureFileMCPDaemon(rootDir)
}
func callTool(name string, args map[string]any) (string, error) {
	return mcp.CallTool(name, args)
}
func runShellInDir(dir, command string, timeout time.Duration) (string, error) {
	return mcp.RunShellInDir(dir, command, timeout)
}

// Diff
func readDiffTail(dir string, n int) []diffEntry { return mcp.ReadDiffTail(dir, n) }
func diffStats(lines []string) (int, int)        { return mcp.DiffStats(lines) }

// Update & watchdog & autostart
func diskVersion(dir string) string                    { return mcp.DiskVersion(dir) }
func updateBannerText(running, onDisk string) string   { return mcp.UpdateBannerText(running, onDisk) }
func cmdUpdate(args []string) int                      { return mcp.CmdUpdate(args) }
func cmdRestartTerminal(args []string) int             { return mcp.CmdRestartTerminal(args) }
func cmdRestartHelper(args []string) int               { return mcp.CmdRestartHelper(args) }
func cmdAutostart(args []string) int                   { return mcp.CmdAutostart(args) }
