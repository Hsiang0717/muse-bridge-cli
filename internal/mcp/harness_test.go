package mcp

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	cfg "muse/internal/config"
	sess "muse/internal/session"
)

func TestEncodePowerShellUTF16LE(t *testing.T) {
	script := "Write-Output '測試OK'"
	enc := EncodePowerShellUTF16LE(script)
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	if len(raw)%2 != 0 {
		t.Fatalf("expected even byte length for UTF-16LE, got %d", len(raw))
	}
	u16 := make([]uint16, len(raw)/2)
	for i := range u16 {
		u16[i] = binary.LittleEndian.Uint16(raw[i*2:])
	}
	got := string(utf16.Decode(u16))
	if got != script {
		t.Fatalf("round-trip mismatch: got %q, want %q", got, script)
	}
}

func TestToolExecArgvStdinCwdAndStructuredJSON(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	// 1. Mutually exclusive command and argv.
	if _, err := CallTool("muse.exec", testExecDecl(map[string]any{
		"command": "echo hi",
		"argv":    []any{"echo", "hi"},
	})); err == nil {
		t.Fatal("expected error when both command and argv are provided")
	}

	// 2. cwd escape must be blocked.
	if _, err := CallTool("muse.exec", testExecDecl(map[string]any{
		"command": "echo hi",
		"cwd":     "..",
	})); err == nil || !strings.Contains(err.Error(), "escapes root") {
		t.Fatalf("expected root escape error, got %v", err)
	}

	// 3. Structured JSON returns job_id, merged stdout/stderr log output, and exit_code with err==nil.
	cmdStr := "echo out-line; echo err-line >&2; exit 7"
	if runtime.GOOS == "windows" {
		cmdStr = "echo out-line & echo err-line 1>&2 & exit /b 7"
	}
	pol := DefaultApprovalPolicy([]cfg.Project{{Name: filepath.Base(dir), Path: dir}}, dir)
	pol.Categories.Exec.HighRisk = ModeAllow
	pol.Categories.Exec.RoutineChange = ModeAllow
	DefaultApprovalGate.SetPolicyForTest(pol)

	jm := NewJobManager(t.TempDir())
	oldJM := DefaultJobManager
	DefaultJobManager = jm
	t.Cleanup(func() {
		jm.StopAll()
		DefaultJobManager = oldJM
	})

	raw, err := CallTool("muse.exec", testExecDecl(map[string]any{
		"command": cmdStr,
		"cwd":     "sub",
		"format":  "json",
	}))
	if err != nil {
		t.Fatalf("format=json should not fail on non-zero exit, got err: %v", err)
	}
	var res struct {
		JobID      string `json:"job_id"`
		Status     string `json:"status"`
		ExitCode   int    `json:"exit_code"`
		TimedOut   bool   `json:"timed_out"`
		Stdout     string `json:"stdout"`
		DurationMs int64  `json:"duration_ms"`
		LogPath    string `json:"log_path"`
		Truncated  bool   `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatalf("unmarshal exec json: %v (raw=%q)", err, raw)
	}
	if res.JobID == "" || res.LogPath == "" {
		t.Fatalf("expected job_id and log_path in exec result: %+v", res)
	}
	if _, ok := jm.Get(res.JobID); !ok {
		t.Fatalf("expected job %s recorded in DefaultJobManager", res.JobID)
	}
	if res.ExitCode != 7 {
		t.Fatalf("exit_code = %d, want 7", res.ExitCode)
	}
	if !strings.Contains(res.Stdout, "out-line") || !strings.Contains(res.Stdout, "err-line") {
		t.Fatalf("stdout missing out-line/err-line: %q", res.Stdout)
	}

	// 4. Argv + stdin (Unix/Linux test runner uses `cat`).
	if runtime.GOOS != "windows" {
		rawArgv, err := CallTool("muse.exec", testExecDecl(map[string]any{
			"argv":   []any{"cat"},
			"stdin":  "hello-from-stdin\n",
			"format": "json",
		}))
		if err != nil {
			t.Fatalf("argv cat failed: %v", err)
		}
		var argvRes ExecResult
		if err := json.Unmarshal([]byte(rawArgv), &argvRes); err != nil {
			t.Fatal(err)
		}
		if argvRes.JobID == "" || argvRes.ExitCode != 0 || argvRes.Stdout != "hello-from-stdin\n" {
			t.Fatalf("unexpected argv result: %+v", argvRes)
		}
	}
}

func TestToolReadEditHashlineEndToEnd(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	orig := "alpha\nbeta\nalpha\n"
	if _, err := CallTool("muse.write", map[string]any{
		"path":    "doc.txt",
		"content": orig,
	}); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	// 1. Default muse.read returns hashline format with snapshot header + LINE:HASH|content.
	hashOut, err := CallTool("muse.read", map[string]any{"path": "doc.txt"})
	if err != nil {
		t.Fatalf("default read failed: %v", err)
	}
	wantSnap := HashlineSnapshot([]byte(orig))
	wantHeader := "[doc.txt#" + wantSnap + "]"
	if !strings.HasPrefix(hashOut, wantHeader+"\n") {
		t.Fatalf("default read missing hashline header %q: %q", wantHeader, hashOut)
	}
	h1 := "1:" + HashlineLineHash("alpha")
	h2 := "2:" + HashlineLineHash("beta")
	h3 := "3:" + HashlineLineHash("alpha")
	if !strings.Contains(hashOut, h1+"|alpha") || !strings.Contains(hashOut, h2+"|beta") || !strings.Contains(hashOut, h3+"|alpha") {
		t.Fatalf("default read missing expected hashline entries: %q", hashOut)
	}

	// 2. raw=true returns unannotated plain text.
	rawOut, err := CallTool("muse.read", map[string]any{"path": "doc.txt", "raw": true})
	if err != nil || rawOut != orig {
		t.Fatalf("raw read mismatch: got=%q want=%q err=%v", rawOut, orig, err)
	}

	// 3. format="json" includes sha256, snapshot, total_lines, and clean content.
	rawJSON, err := CallTool("muse.read", map[string]any{
		"path":   "doc.txt",
		"format": "json",
	})
	if err != nil {
		t.Fatalf("read json failed: %v", err)
	}
	var meta struct {
		SHA256     string `json:"sha256"`
		Snapshot   string `json:"snapshot"`
		TotalLines int    `json:"total_lines"`
		Content    string `json:"content"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &meta); err != nil {
		t.Fatal(err)
	}
	if len(meta.SHA256) != 64 || meta.Snapshot != wantSnap || meta.TotalLines != 4 || meta.Content != orig {
		t.Fatalf("unexpected read metadata: %+v", meta)
	}

	// 4. Stale snapshot must fail without mutating the file.
	if _, err := CallTool("muse.edit", map[string]any{
		"path":     "doc.txt",
		"snapshot": "0000",
		"edits": []any{
			map[string]any{"op": "replace", "start": h2, "lines": []any{"BETA"}},
		},
	}); err == nil || !strings.Contains(err.Error(), "snapshot mismatch") {
		t.Fatalf("expected snapshot mismatch error, got %v", err)
	}

	// 5. Bad line hash must fail without mutating the file.
	badHash := "2:00"
	if HashlineLineHash("beta") == "00" {
		badHash = "2:ff"
	}
	if _, err := CallTool("muse.edit", map[string]any{
		"path":     "doc.txt",
		"snapshot": meta.Snapshot,
		"edits": []any{
			map[string]any{"op": "replace", "start": badHash, "lines": []any{"BETA"}},
		},
	}); err == nil || !strings.Contains(err.Error(), "anchor mismatch") {
		t.Fatalf("expected anchor mismatch error, got %v", err)
	}
	if cur, _ := os.ReadFile(filepath.Join(dir, "doc.txt")); string(cur) != orig {
		t.Fatalf("rejected edits mutated file: %q", string(cur))
	}

	// 6. Valid atomic multi-edit with matching snapshot succeeds and updates snapshot.
	out, err := CallTool("muse.edit", map[string]any{
		"path":     "doc.txt",
		"snapshot": meta.Snapshot,
		"edits": []any{
			map[string]any{"op": "replace", "start": h1, "lines": []any{"ALPHA"}},
			map[string]any{"op": "replace", "start": h3, "lines": []any{"ALPHA"}},
		},
	})
	if err != nil || !strings.Contains(out, "2 edit(s)") {
		t.Fatalf("hashline edit failed: out=%q err=%v", out, err)
	}
	wantEdited := "ALPHA\nbeta\nALPHA\n"
	if !strings.Contains(out, "[#"+HashlineSnapshot([]byte(wantEdited))+"]") {
		t.Fatalf("edit output missing updated snapshot: %q", out)
	}
	gotBytes, err := os.ReadFile(filepath.Join(dir, "doc.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != wantEdited {
		t.Fatalf("unexpected edited content: %q", string(gotBytes))
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".muse-atomic-") {
			t.Fatalf("leftover atomic temp file: %s", e.Name())
		}
	}
}

func TestToolExecShortCommandJobNoDuplicateNotify(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	jm := NewJobManager(t.TempDir())
	oldJM := DefaultJobManager
	DefaultJobManager = jm
	t.Cleanup(func() {
		jm.StopAll()
		DefaultJobManager = oldJM
	})

	notified := make(chan string, 4)
	jm.notifyFn = func(projectRoot, sessionTarget, text string) error {
		notified <- text
		return nil
	}

	out, err := CallTool("muse.exec", testExecDecl(map[string]any{
		"command":        "echo short-ok",
		"notify":         true,
		"notify_session": "sess-short-1",
	}))
	if err != nil {
		t.Fatalf("short muse.exec failed: %v", err)
	}
	if !strings.HasPrefix(out, "[job_id=job-") || !strings.Contains(out, "short-ok") {
		t.Fatalf("expected [job_id=...] prefix and output, got %q", out)
	}
	jobs := jm.List(dir, "")
	if len(jobs) != 1 {
		t.Fatalf("expected exactly 1 job record, got %d", len(jobs))
	}
	if jobs[0].Status != "done" || jobs[0].Notify || jobs[0].NotifyStatus != "disabled" {
		t.Fatalf("short sync job should be done with notify disabled: %+v", jobs[0])
	}
	select {
	case msg := <-notified:
		t.Fatalf("short synchronous muse.exec must not emit duplicate notification, got %q", msg)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestToolExecBackgroundRequiresAskAndReturnsImmediately(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	jm := NewJobManager(t.TempDir())
	oldJM := DefaultJobManager
	DefaultJobManager = jm
	t.Cleanup(func() {
		jm.StopAll()
		DefaultJobManager = oldJM
	})

	notified := make(chan string, 4)
	jm.notifyFn = func(projectRoot, sessionTarget, text string) error {
		notified <- text
		return nil
	}

	// 1. With categories.exec.background=ask, an otherwise-allowed command requires ask + no grant when background=true.
	bgPol := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	bgPol.Categories.Exec.Background = BgExecAsk
	DefaultApprovalGate.SetPolicyForTest(bgPol)
	allowArgs := testExecDecl(map[string]any{
		"command":        "echo bg-ok",
		"background":     true,
		"notify_session": "sess-bg-1",
	})
	_, err := CallTool("muse.exec", allowArgs)
	if err == nil {
		t.Fatal("background=true must default to approval_required")
	}
	var ae ApprovalError
	if jerr := json.Unmarshal([]byte(err.Error()), &ae); jerr != nil {
		t.Fatalf("expected ApprovalError JSON, got %q", err.Error())
	}
	if ae.Code != "approval_required" || ae.RuleID != "exec.background" {
		t.Fatalf("unexpected background approval error: %+v", ae)
	}
	pend := DefaultApprovalGate.ListPending()
	if len(pend) != 1 || pend[0].AllowGrant || pend[0].AllowPersistent {
		t.Fatalf("background exec pending item must disallow grants: %+v", pend)
	}

	// 2. Direct toolExec (post-approval execution) returns immediately with job_id.
	sleepCmd := "sleep 5"
	if runtime.GOOS == "windows" {
		sleepCmd = "ping -n 6 127.0.0.1 >nul"
	}
	args := testExecDecl(map[string]any{
		"command":        sleepCmd,
		"background":     true,
		"notify_session": "sess-bg-1",
	})
	start := time.Now()
	out, err := toolExec(dir, args)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("toolExec background failed: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("background exec should return immediately, took %s", elapsed)
	}
	if !strings.HasPrefix(out, "[JOB-STARTED] job_id=job-") {
		t.Fatalf("unexpected background exec response: %q", out)
	}
	jobs := jm.List(dir, "")
	if len(jobs) != 1 || !jobs[0].Notify || jobs[0].NotifySession != "sess-bg-1" {
		t.Fatalf("unexpected background job snapshot: %+v", jobs)
	}
	_, _ = jm.Kill(jobs[0].JobID)
}

func TestToolExecAutoDetachReturnsTagAndNotifies(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	jm := NewJobManager(t.TempDir())
	oldJM := DefaultJobManager
	DefaultJobManager = jm
	jm.notifyTTL = 2 * time.Second
	jm.retryDelays = []time.Duration{20 * time.Millisecond}
	t.Cleanup(func() {
		jm.StopAll()
		DefaultJobManager = oldJM
	})

	notified := make(chan string, 4)
	jm.notifyFn = func(projectRoot, sessionTarget, text string) error {
		notified <- text
		return nil
	}

	cmdStr := "echo before; sleep 0.6; echo after"
	if runtime.GOOS == "windows" {
		cmdStr = "echo before & ping -n 2 127.0.0.1 >nul & echo after"
	}
	pol := DefaultApprovalPolicy([]cfg.Project{{Name: filepath.Base(dir), Path: dir}}, dir)
	pol.Categories.Exec.HighRisk = ModeAllow
	pol.Categories.Exec.RoutineChange = ModeAllow
	DefaultApprovalGate.SetPolicyForTest(pol)

	out, err := CallTool("muse.exec", testExecDecl(map[string]any{
		"command":              cmdStr,
		"detach_after_seconds": float64(0.15),
		"timeout_seconds":      float64(10),
		"notify":               true,
		"notify_session":       "sess-detach-1",
	}))
	if err != nil {
		t.Fatalf("auto-detach muse.exec failed: %v", err)
	}
	if !strings.HasPrefix(out, "[AUTO-DETACHED] job_id=job-") || !strings.Contains(out, "notify=true") {
		t.Fatalf("expected [AUTO-DETACHED] response with notify=true, got %q", out)
	}
	select {
	case msg := <-notified:
		if !strings.Contains(msg, "[MUSE-JOB-EVENT]") || !strings.Contains(msg, "status=done") {
			t.Fatalf("unexpected auto-detach notification: %q", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auto-detach completion notification")
	}
}

func TestJobManagerLifecycleNotifyReadKillAndStall(t *testing.T) {
	dir := t.TempDir()
	logDir := t.TempDir()
	jm := NewJobManager(logDir)
	jm.notifyTTL = 2 * time.Second
	jm.retryDelays = []time.Duration{20 * time.Millisecond}
	defer jm.StopAll()

	var (
		mu     sync.Mutex
		events []string
	)
	notified := make(chan string, 4)
	jm.notifyFn = func(projectRoot, sessionTarget, text string) error {
		mu.Lock()
		events = append(events, text)
		mu.Unlock()
		notified <- text
		return nil
	}

	// 1. Short job completes -> notifies once + log readable by offset & tail.
	cmd := "echo line1; echo line2"
	if runtime.GOOS == "windows" {
		cmd = "echo line1 & echo line2"
	}
	snap, err := jm.Start(JobSpec{
		Exec:        ExecSpec{Command: cmd, Dir: dir},
		ProjectRoot: dir,
		Label:       "demo-job",
		Timeout:     10 * time.Second,
		Notify:      true,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	select {
	case msg := <-notified:
		if !strings.Contains(msg, "[MUSE-JOB-EVENT]") || !strings.Contains(msg, "job="+snap.JobID) || !strings.Contains(msg, "status=done") || !strings.Contains(msg, "exit=0") {
			t.Fatalf("unexpected notification payload: %q", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for job completion notification")
	}

	gotSnap, ok := jm.Get(snap.JobID)
	if !ok || gotSnap.Status != "done" {
		t.Fatalf("expected done snapshot, got %+v (ok=%v)", gotSnap, ok)
	}
	// Read by byte offset then tail.
	r1, err := jm.ReadLog(snap.JobID, 0, 5, 0)
	if err != nil || len(r1.Content) == 0 || r1.NextOffset <= 0 {
		t.Fatalf("segmented ReadLog failed: %+v err=%v", r1, err)
	}
	rTail, err := jm.ReadLog(snap.JobID, -1, 4096, 10)
	if err != nil || !strings.Contains(rTail.Content, "line2") {
		t.Fatalf("tail ReadLog failed: %+v err=%v", rTail, err)
	}

	// 2. Idle watchdog emits stalled event once, then Kill stops the job.
	sleepCmd := "echo starting; sleep 10"
	if runtime.GOOS == "windows" {
		sleepCmd = "echo starting & ping -n 15 127.0.0.1 >nul"
	}
	snap2, err := jm.Start(JobSpec{
		Exec:        ExecSpec{Command: sleepCmd, Dir: dir},
		ProjectRoot: dir,
		Label:       "stall-job",
		Timeout:     15 * time.Second,
		IdleTimeout: 120 * time.Millisecond,
		Notify:      true,
	})
	if err != nil {
		t.Fatalf("Start stall job failed: %v", err)
	}
	select {
	case msg := <-notified:
		if !strings.Contains(msg, "job="+snap2.JobID) || !strings.Contains(msg, "status=stalled") {
			t.Fatalf("expected stalled notification, got %q", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stalled notification")
	}

	killed, err := jm.Kill(snap2.JobID)
	if err != nil || killed.Status != "killed" {
		t.Fatalf("Kill failed: %+v err=%v", killed, err)
	}
	select {
	case msg := <-notified:
		if !strings.Contains(msg, "job="+snap2.JobID) || !strings.Contains(msg, "status=killed") {
			t.Fatalf("expected killed notification, got %q", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for killed notification")
	}
}

func TestJobManagerNotifyRetryAndExpiry(t *testing.T) {
	dir := t.TempDir()
	jm := NewJobManager(t.TempDir())
	jm.notifyTTL = 500 * time.Millisecond
	jm.retryDelays = []time.Duration{25 * time.Millisecond}
	defer jm.StopAll()

	attempts := 0
	done := make(chan struct{})
	jm.notifyFn = func(projectRoot, sessionTarget, text string) error {
		attempts++
		if attempts < 3 {
			return errors.New("temporary offline")
		}
		close(done)
		return nil
	}

	cmd := "echo ok"
	snap, err := jm.Start(JobSpec{
		Exec:        ExecSpec{Command: cmd, Dir: dir},
		ProjectRoot: dir,
		Timeout:     5 * time.Second,
		Notify:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("retry did not succeed (attempts=%d)", attempts)
	}
	// Allow goroutine to record notifyStatus="sent".
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s, ok := jm.Get(snap.JobID); ok && s.NotifyStatus == "sent" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	s, _ := jm.Get(snap.JobID)
	t.Fatalf("expected notify_status=sent, got %+v", s)
}

func TestAdminJobsEndpoint(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)
	withServeToken(t, "test-secret-token-123456")

	// /admin/jobs enforces admin bearer auth and returns JSON.
	withAdminToken(t, "test-secret-token-123456")
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/admin/jobs", nil)
	rec := httptest.NewRecorder()
	HandleAdminJobs(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}
	req.Header.Set("Authorization", "Bearer test-secret-token-123456")
	rec = httptest.NewRecorder()
	HandleAdminJobs(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got %d", rec.Code)
	}
}

func TestFreshProjectSessionAndFireAndForget(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)

	// Simulate another muse process updating muse-config.json on disk.
	updated := cfg.Config{
		NodeID:  "test",
		Current: dir,
		Projects: []cfg.Project{{
			Name:         filepath.Base(dir),
			Path:         dir,
			SessionID:    "sess-disk-999",
			SessionTitle: "muse: disk",
		}},
	}
	b, _ := json.MarshalIndent(updated, "", "  ")
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(cfg.ConfigPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	// Ensure mtime is strictly newer than cfgModTime on coarse filesystems.
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(cfg.ConfigPath(), future, future)

	id, title, ok := cfg.FreshProjectSession(dir)
	if !ok || id != "sess-disk-999" || title != "muse: disk" {
		t.Fatalf("FreshProjectSession did not pick up on-disk update: id=%q title=%q ok=%v", id, title, ok)
	}

	var gotSession, gotText string
	s := &sess.GatewaySender{
		SendFn: func(sessionID, text string, onPartial, onTool func(string)) (string, error) {
			gotSession = sessionID
			gotText = text
			return "", nil
		},
	}
	if err := s.SendFireAndForgetIn("sess-disk-999", "[MUSE-JOB-EVENT] job=job-1 status=done"); err != nil {
		t.Fatalf("SendFireAndForgetIn failed: %v", err)
	}
	if gotSession != "sess-disk-999" || !strings.Contains(gotText, "[MUSE-JOB-EVENT]") {
		t.Fatalf("unexpected fire-and-forget call: session=%q text=%q", gotSession, gotText)
	}
}

func TestWindowsNativePwshUTF8AndBatchGuard(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows-only ground-truth test")
	}
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	pol := DefaultApprovalPolicy([]cfg.Project{{Name: filepath.Base(dir), Path: dir}}, dir)
	pol.Categories.Exec.HighRisk = ModeAllow
	DefaultApprovalGate.SetPolicyForTest(pol)

	// 1. Real pwsh -EncodedCommand with CJK UTF-8 output and separate stderr.
	raw, err := CallTool("muse.exec", testExecDecl(map[string]any{
		"command": "Write-Output '測試UTF8-OK'; [Console]::Error.WriteLine('err-中文'); exit 3",
		"shell":   "pwsh",
		"format":  "json",
	}))
	if err != nil {
		t.Fatalf("pwsh exec failed: %v", err)
	}
	var res ExecResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatalf("unmarshal: %v (raw=%q)", err, raw)
	}
	if res.ExitCode != 3 {
		t.Fatalf("exit_code = %d, want 3", res.ExitCode)
	}
	if !strings.Contains(res.Stdout, "測試UTF8-OK") || !strings.Contains(res.Stdout, "err-中文") {
		t.Fatalf("stdout missing CJK UTF-8 stdout/stderr text: %q", res.Stdout)
	}

	// 2. .cmd file with newline in argv must be rejected by validateArgvSafety.
	batPath := filepath.Join(dir, "echo.cmd")
	if err := os.WriteFile(batPath, []byte("@echo %*\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CallTool("muse.exec", testExecDecl(map[string]any{
		"argv": []any{batPath, "bad\narg"},
	})); err == nil || !strings.Contains(err.Error(), ".bat/.cmd") {
		t.Fatalf("expected .bat/.cmd safety rejection, got %v", err)
	}

	// 3. Real Windows Job Object process-tree kill via JobManager.
	jm := NewJobManager(t.TempDir())
	defer jm.StopAll()
	snap, err := jm.Start(JobSpec{
		Exec: ExecSpec{
			Command: "Write-Output 'tree-ready'; Start-Sleep -Seconds 30",
			Shell:   "pwsh",
			Dir:     dir,
		},
		ProjectRoot: dir,
		Label:       "win-job-tree",
		Timeout:     30 * time.Second,
		Notify:      false,
	})
	if err != nil {
		t.Fatalf("Start windows job failed: %v", err)
	}
	time.Sleep(400 * time.Millisecond)
	killed, err := jm.Kill(snap.JobID)
	if err != nil || killed.Status != "killed" {
		t.Fatalf("Kill windows job failed: %+v err=%v", killed, err)
	}
}

func TestExecAutoDetachHandoffPreservesOutputAndNotifies(t *testing.T) {
	dir := t.TempDir()
	jm := NewJobManager(t.TempDir())
	jm.notifyTTL = 2 * time.Second
	jm.retryDelays = []time.Duration{20 * time.Millisecond}
	defer jm.StopAll()

	notified := make(chan string, 2)
	jm.notifyFn = func(projectRoot, sessionTarget, text string) error {
		notified <- text
		return nil
	}

	// Command prints before detach, sleeps past detach threshold, prints after detach, then exits 0.
	spec := ExecSpec{
		Command: "echo before-detach; sleep 0.6; echo after-detach",
		Dir:     dir,
		Timeout: 10 * time.Second,
	}
	if runtime.GOOS == "windows" {
		spec = ExecSpec{
			Command: "Write-Output 'before-detach'; Start-Sleep -Milliseconds 700; Write-Output 'after-detach'",
			Shell:   "pwsh",
			Dir:     dir,
			Timeout: 10 * time.Second,
		}
	}

	res, err := RunExecSpecWithAutoDetach(spec, AutoDetachOpts{
		Manager:     jm,
		DetachAfter: 180 * time.Millisecond,
		JobTimeout:  10 * time.Second,
		ProjectRoot: dir,
		Label:       "auto-handoff",
		Notify:      true,
	})
	if err != nil {
		t.Fatalf("RunExecSpecWithAutoDetach failed: %v", err)
	}
	if !res.Detached || res.JobID == "" || !res.Notify {
		t.Fatalf("expected auto-detached result, got %+v", res)
	}

	// Wait for the promoted background job to complete and fire notification.
	select {
	case msg := <-notified:
		if !strings.Contains(msg, "[MUSE-JOB-EVENT]") || !strings.Contains(msg, "job="+res.JobID) || !strings.Contains(msg, "status=done") {
			t.Fatalf("unexpected notification: %q", msg)
		}
	case <-time.After(6 * time.Second):
		snap, _ := jm.Get(res.JobID)
		t.Fatalf("timed out waiting for auto-detached job completion (snap=%+v)", snap)
	}

	// Verify BOTH pre-detach and post-detach output landed in the job log.
	logRes, err := jm.ReadLog(res.JobID, 0, 8192, 0)
	if err != nil {
		t.Fatalf("ReadLog failed: %v", err)
	}
	if !strings.Contains(logRes.Content, "before-detach") || !strings.Contains(logRes.Content, "after-detach") {
		t.Fatalf("log missing pre/post detach output: %q", logRes.Content)
	}

	// Verify resolveExecDetachAfter defaults and overrides.
	if d := resolveExecDetachAfter(map[string]any{}, 60*time.Second); d != DefaultExecDetachAfter {
		t.Fatalf("default detach = %s, want %s", d, DefaultExecDetachAfter)
	}
	if d := resolveExecDetachAfter(map[string]any{"detach_after_seconds": float64(0)}, 60*time.Second); d != 0 {
		t.Fatalf("explicit 0 detach = %s, want 0", d)
	}
	if d := resolveExecDetachAfter(map[string]any{"timeout_seconds": float64(5)}, 5*time.Second); d != 0 {
		t.Fatalf("short explicit timeout should disable auto-detach, got %s", d)
	}
}
