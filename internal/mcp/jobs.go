package mcp

// Native local job harness built directly into `muse serve` (zero hc dependency):
//   - Runs long-lived commands in the background with OS process-tree tracking
//     (Windows Job Object / Unix PGID).
//   - Streams output to capped log files outside any git repository.
//   - Monitors completion purely locally via OS event wait (cmd.Wait) plus
//     optional timeout and idle/stalled watchdog timers — zero LLM polling.
//   - Wakes the cloud Muse Agent once on terminal state (or stall) via
//     sess.GatewaySender.SendFireAndForgetIn, with bounded offline retry and expiry.

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	cfg "muse/internal/config"
	sess "muse/internal/session"
)

const (
	DefaultJobTimeout     = 30 * time.Minute
	MaxJobTimeout         = 24 * time.Hour
	maxJobLogBytes        = 16 << 20 // 16 MiB cap per job log file
	jobReadDefaultBytes   = 64 << 10 // 64 KiB per segmented read
	jobReadMaxBytes       = maxCmdOutputBytes
	syncJobRetainDuration = 2 * time.Hour
	syncJobMaxRetained    = 40
	bgJobRetainDuration   = 7 * 24 * time.Hour
	bgJobMaxRetained      = 64
	defaultJobNotifyTTL   = 20 * time.Minute
	jobTailPreviewLines   = 6
	jobTailPreviewMaxRune = 400
	jobContextMaxRunes    = 500

	JobModeSync         = "sync"
	JobModeAutoDetached = "auto_detached"
	JobModeBackground   = "background"

	JobFilterBG      = "bg"
	JobFilterAll     = "all"
	JobFilterRunning = "running"
	JobFilterFailed  = "failed"
	JobFilterDone    = "done"
)

func sanitizeJobContext(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = cfg.RedactSensitiveOutput(s)
	if r := []rune(s); len(r) > jobContextMaxRunes {
		s = string(r[:jobContextMaxRunes])
	}
	return s
}

func deriveJobCommand(spec ExecSpec) string {
	if spec.Command != "" {
		return sanitizeJobContext(strings.Join(strings.Fields(spec.Command), " "))
	}
	if len(spec.Argv) > 0 {
		return sanitizeJobContext(strings.Join(spec.Argv, " "))
	}
	return ""
}

func effectiveJobMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case JobModeSync:
		return JobModeSync
	case JobModeAutoDetached:
		return JobModeAutoDetached
	case JobModeBackground:
		return JobModeBackground
	default:
		// Treat empty/legacy persisted jobs as background so they remain visible and retained.
		return JobModeBackground
	}
}

func isFailedJobStatus(status string) bool {
	switch status {
	case "failed", "timeout", "killed", "interrupted":
		return true
	default:
		return false
	}
}

// MatchesJobFilter evaluates whether a job matches a shared TUI/admin filter:
// "bg" | "all" | "running" | "failed" | "done".
func MatchesJobFilter(status, mode string, stalled bool, filter string) bool {
	switch strings.ToLower(strings.TrimSpace(filter)) {
	case "", JobFilterAll:
		return true
	case JobFilterBG:
		return status == "running" || effectiveJobMode(mode) != JobModeSync || isFailedJobStatus(status) || stalled
	case JobFilterRunning:
		return status == "running"
	case JobFilterFailed:
		return isFailedJobStatus(status) || stalled
	case JobFilterDone:
		return status == "done"
	default:
		return false
	}
}

type JobSpec struct {
	Exec          ExecSpec
	ProjectRoot   string
	Mode          string
	Label         string
	Command       string
	Reason        string
	Scope         string
	Risk          string
	Expected      string
	JobName       string
	Params        map[string]string
	Cwd           string
	PolicyHash    string
	SealedSHA256  string
	ApprovalID    string
	OpHash        string
	TriggerSource string
	FixedJobID    string
	Timeout       time.Duration
	IdleTimeout   time.Duration
	Notify        bool
	NotifySession string
}

type JobSnapshot struct {
	JobID         string            `json:"job_id"`
	Mode          string            `json:"mode,omitempty"`
	Label         string            `json:"label,omitempty"`
	Command       string            `json:"command,omitempty"`
	Reason        string            `json:"reason,omitempty"`
	Scope         string            `json:"scope,omitempty"`
	Risk          string            `json:"risk,omitempty"`
	Expected      string            `json:"expected,omitempty"`
	JobName       string            `json:"job_name,omitempty"`
	Params        map[string]string `json:"params,omitempty"`
	Cwd           string            `json:"cwd,omitempty"`
	PolicyHash    string            `json:"policy_hash,omitempty"`
	SealedSHA256  string            `json:"sealed_sha256,omitempty"`
	ApprovalID    string            `json:"approval_id,omitempty"`
	OpHash        string            `json:"op_hash,omitempty"`
	TriggerSource string            `json:"trigger_source,omitempty"`
	Project       string            `json:"project"`
	Status        string            `json:"status"` // running, done, failed, timeout, killed, interrupted
	PID           int    `json:"pid"`
	ExitCode      *int   `json:"exit_code,omitempty"`
	StartedAt     string `json:"started_at"`
	FinishedAt    string `json:"finished_at,omitempty"`
	DurationMs    int64  `json:"duration_ms"`
	LogPath       string `json:"log_path"`
	LogBytes      int64  `json:"log_bytes"`
	Truncated     bool   `json:"truncated,omitempty"`
	Stalled       bool   `json:"stalled,omitempty"`
	Notify        bool   `json:"notify"`
	NotifySession string `json:"notify_session,omitempty"`
	NotifyStatus  string `json:"notify_status,omitempty"` // pending, sent, failed, expired, disabled
	NotifyError   string `json:"notify_error,omitempty"`
	NotifyWarning string `json:"notify_warning,omitempty"`
}

// cappedLogWriter writes command stdout/stderr into a bounded log file while
// tracking total bytes and last output timestamp for idle/stalled detection.
type cappedLogWriter struct {
	mu           sync.Mutex
	file         *os.File
	limit        int64
	written      int64
	truncated    bool
	lastOutputAt time.Time
}

func newCappedLogWriter(path string, limit int64) (*cappedLogWriter, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	return &cappedLogWriter{
		file:         f,
		limit:        limit,
		lastOutputAt: time.Now(),
	}, nil
}

func (w *cappedLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lastOutputAt = time.Now()
	if w.file == nil {
		return len(p), nil
	}
	rem := w.limit - w.written
	if rem <= 0 {
		w.truncated = true
		return len(p), nil
	}
	toWrite := p
	if int64(len(toWrite)) > rem {
		toWrite = toWrite[:rem]
		w.truncated = true
	}
	n, err := w.file.Write(toWrite)
	w.written += int64(n)
	if err != nil {
		return n, err
	}
	return len(p), nil
}

func (w *cappedLogWriter) stats() (written int64, truncated bool, lastOut time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.written, w.truncated, w.lastOutputAt
}

func (w *cappedLogWriter) Close() {
	w.mu.Lock()
	f := w.file
	w.file = nil
	w.mu.Unlock()
	if f != nil {
		_ = f.Close()
	}
}

type managedJob struct {
	mu               sync.Mutex
	id               string
	mode             string
	label            string
	command          string
	reason           string
	scope            string
	risk             string
	expected         string
	jobName          string
	params           map[string]string
	cwd              string
	policyHash       string
	sealedSHA256     string
	approvalID       string
	opHash           string
	triggerSource    string
	projectRoot      string
	status           string
	pid              int
	exitCode         *int
	startedAt        time.Time
	finishedAt       time.Time
	logPath          string
	logBytes         int64
	truncated        bool
	logWriter        *cappedLogWriter
	proc             *procHandle
	killedByUser     bool
	shuttingDown     bool
	stalled          bool
	notify           bool
	notifySession    string
	notifyStatus     string
	notifyError      string
	notifyWarning    string
	terminalNotified bool
	doneCh           chan struct{}
	doneClosed       bool
}

func (j *managedJob) closeDoneLocked() {
	if j.doneCh != nil && !j.doneClosed {
		close(j.doneCh)
		j.doneClosed = true
	}
}

func (j *managedJob) snapshot() JobSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	written, trunc := j.logBytes, j.truncated
	if j.logWriter != nil {
		written, trunc, _ = j.logWriter.stats()
	}
	end := time.Now()
	if !j.finishedAt.IsZero() {
		end = j.finishedAt
	}
	snap := JobSnapshot{
		JobID:         j.id,
		Mode:          j.mode,
		Label:         j.label,
		Command:       j.command,
		Reason:        j.reason,
		Scope:         j.scope,
		Risk:          j.risk,
		Expected:      j.expected,
		JobName:       j.jobName,
		Params:        copyStringMap(j.params),
		Cwd:           j.cwd,
		PolicyHash:    j.policyHash,
		SealedSHA256:  j.sealedSHA256,
		ApprovalID:    j.approvalID,
		OpHash:        j.opHash,
		TriggerSource: j.triggerSource,
		Project:       j.projectRoot,
		Status:        j.status,
		PID:           j.pid,
		StartedAt:     j.startedAt.Format(time.RFC3339),
		DurationMs:    end.Sub(j.startedAt).Milliseconds(),
		LogPath:       j.logPath,
		LogBytes:      written,
		Truncated:     trunc,
		Stalled:       j.stalled,
		Notify:        j.notify,
		NotifySession: j.notifySession,
		NotifyStatus:  j.notifyStatus,
		NotifyError:   j.notifyError,
		NotifyWarning: j.notifyWarning,
	}
	if j.exitCode != nil {
		c := *j.exitCode
		snap.ExitCode = &c
	}
	if !j.finishedAt.IsZero() {
		snap.FinishedAt = j.finishedAt.Format(time.RFC3339)
	}
	return snap
}

type jobNotifyFunc func(projectRoot, sessionTarget, text string) error

type JobManager struct {
	mu          sync.Mutex
	persistMu   sync.Mutex
	jobs        map[string]*managedJob
	logDir      string
	loadedDir   string
	notifyFn    jobNotifyFunc
	notifyTTL   time.Duration
	retryDelays    []time.Duration
	retainDuration time.Duration
	maxRetained    int
	outbox         *OutboxStore
	senderMu       sync.Mutex
	sender      *sess.GatewaySender
	stopCh      chan struct{}
	stopOnce    sync.Once
	wg          sync.WaitGroup
}

func NewJobManager(logDir string) *JobManager {
	jm := &JobManager{
		jobs:        map[string]*managedJob{},
		logDir:      logDir,
		notifyTTL:   defaultJobNotifyTTL,
		retryDelays: []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second, 2 * time.Minute},
		stopCh:      make(chan struct{}),
	}
	if logDir != "" {
		jm.ensureLoaded()
	}
	return jm
}

var DefaultJobManager = NewJobManager("")

func generateJobID() string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("job-%x", time.Now().UnixNano()&0xffffffff)
	}
	return "job-" + hex.EncodeToString(buf)
}

func (m *JobManager) Start(spec JobSpec) (JobSnapshot, error) {
	m.ensureLoaded()
	if spec.Timeout <= 0 {
		spec.Timeout = DefaultJobTimeout
	}
	if spec.Timeout > MaxJobTimeout {
		spec.Timeout = MaxJobTimeout
	}
	dir := m.stateDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return JobSnapshot{}, fmt.Errorf("create job log dir: %w", err)
	}

	cmd, cleanup, err := buildExecCmd(spec.Exec)
	if err != nil {
		return JobSnapshot{}, err
	}

	id := strings.TrimSpace(spec.FixedJobID)
	if id == "" || !isValidJobID(id) {
		id = generateJobID()
	}
	logPath := filepath.Join(dir, id+".log")
	lw, err := newCappedLogWriter(logPath, maxJobLogBytes)
	if err != nil {
		cleanup()
		return JobSnapshot{}, fmt.Errorf("create job log: %w", err)
	}
	cmd.Stdout = lw
	cmd.Stderr = lw

	if err := cmd.Start(); err != nil {
		lw.Close()
		_ = os.Remove(logPath)
		cleanup()
		return JobSnapshot{}, err
	}
	proc := attachProcTree(cmd)

	notifyStatus := "disabled"
	if spec.Notify {
		notifyStatus = "pending"
	}
	cmdSummary := sanitizeJobContext(spec.Command)
	if cmdSummary == "" {
		cmdSummary = deriveJobCommand(spec.Exec)
	}
	cwd := strings.TrimSpace(spec.Cwd)
	if cwd == "" {
		cwd = strings.TrimSpace(spec.Exec.Dir)
	}
	job := &managedJob{
		id:            id,
		mode:          strings.TrimSpace(spec.Mode),
		label:         strings.TrimSpace(spec.Label),
		command:       cmdSummary,
		reason:        sanitizeJobContext(spec.Reason),
		scope:         sanitizeJobContext(spec.Scope),
		risk:          sanitizeJobContext(spec.Risk),
		expected:      sanitizeJobContext(spec.Expected),
		jobName:       strings.TrimSpace(spec.JobName),
		params:        copyStringMap(spec.Params),
		cwd:           cwd,
		policyHash:    strings.TrimSpace(spec.PolicyHash),
		sealedSHA256:  strings.TrimSpace(spec.SealedSHA256),
		approvalID:    strings.TrimSpace(spec.ApprovalID),
		opHash:        strings.TrimSpace(spec.OpHash),
		triggerSource: strings.TrimSpace(spec.TriggerSource),
		projectRoot:   spec.ProjectRoot,
		status:        "running",
		pid:           cmd.Process.Pid,
		startedAt:     time.Now(),
		logPath:       logPath,
		logWriter:     lw,
		proc:          proc,
		notify:        spec.Notify,
		notifySession: strings.TrimSpace(spec.NotifySession),
		notifyStatus:  notifyStatus,
		notifyWarning: sess.NotifyWarningFor(spec.Notify, spec.NotifySession),
		doneCh:        make(chan struct{}),
	}

	m.mu.Lock()
	m.pruneLocked(time.Now())
	m.jobs[id] = job
	m.mu.Unlock()
	m.save()

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	m.validateNotifyTargetAsync(job)
	m.wg.Add(1)
	go m.watchJob(job, waitCh, cleanup, spec.Timeout, spec.IdleTimeout)
	return job.snapshot(), nil
}

// switchableWriter buffers command output in memory while an exec call is
// still synchronous, and atomically flushes + redirects all future writes
// into a cappedLogWriter when the running process is promoted to a job.
type switchableWriter struct {
	mu       sync.Mutex
	buf      *boundedBuffer
	promoted *cappedLogWriter
}

func newSwitchableWriter(limit int) *switchableWriter {
	return &switchableWriter{buf: &boundedBuffer{limit: limit}}
}

func (w *switchableWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.promoted != nil {
		return w.promoted.Write(p)
	}
	return w.buf.Write(p)
}

func (w *switchableWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *switchableWriter) Truncated() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Truncated()
}

func (w *switchableWriter) promote(lw *cappedLogWriter) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.promoted != nil {
		return
	}
	if initial := w.buf.String(); initial != "" {
		_, _ = lw.Write([]byte(initial))
	}
	w.promoted = lw
}

type adoptSpec struct {
	PID           int
	Proc          *procHandle
	WaitCh        <-chan error
	Cleanup       func()
	StdoutW       *switchableWriter
	StderrW       *switchableWriter
	StartedAt     time.Time
	ProjectRoot   string
	Label         string
	Timeout       time.Duration
	IdleTimeout   time.Duration
	Notify        bool
	NotifySession string
}

// Adopt transfers ownership of an already-running process (started by
// muse.exec) into the job manager without killing or restarting it.
func (m *JobManager) Adopt(a adoptSpec) (JobSnapshot, error) {
	m.ensureLoaded()
	if a.Timeout <= 0 {
		a.Timeout = DefaultJobTimeout
	}
	if a.Timeout > MaxJobTimeout {
		a.Timeout = MaxJobTimeout
	}
	dir := m.stateDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return JobSnapshot{}, fmt.Errorf("create job log dir: %w", err)
	}
	id := generateJobID()
	logPath := filepath.Join(dir, id+".log")
	lw, err := newCappedLogWriter(logPath, maxJobLogBytes)
	if err != nil {
		return JobSnapshot{}, fmt.Errorf("create job log: %w", err)
	}
	if a.StdoutW != nil {
		a.StdoutW.promote(lw)
	}
	if a.StderrW != nil {
		a.StderrW.promote(lw)
	}

	notifyStatus := "disabled"
	if a.Notify {
		notifyStatus = "pending"
	}
	started := a.StartedAt
	if started.IsZero() {
		started = time.Now()
	}
	job := &managedJob{
		id:            id,
		label:         strings.TrimSpace(a.Label),
		projectRoot:   a.ProjectRoot,
		status:        "running",
		pid:           a.PID,
		startedAt:     started,
		logPath:       logPath,
		logWriter:     lw,
		proc:          a.Proc,
		notify:        a.Notify,
		notifySession: strings.TrimSpace(a.NotifySession),
		notifyStatus:  notifyStatus,
		notifyWarning: sess.NotifyWarningFor(a.Notify, a.NotifySession),
		doneCh:        make(chan struct{}),
	}

	m.mu.Lock()
	m.pruneLocked(time.Now())
	m.jobs[id] = job
	m.mu.Unlock()
	m.save()

	cleanup := a.Cleanup
	if cleanup == nil {
		cleanup = func() {}
	}
	rem := a.Timeout - time.Since(started)
	if rem < time.Second {
		rem = time.Second
	}
	m.validateNotifyTargetAsync(job)
	m.wg.Add(1)
	go m.watchJob(job, a.WaitCh, cleanup, rem, a.IdleTimeout)
	return job.snapshot(), nil
}

func (m *JobManager) watchJob(job *managedJob, waitCh <-chan error, cleanup func(), timeout, idleTimeout time.Duration) {
	defer m.wg.Done()
	defer func() {
		job.mu.Lock()
		job.closeDoneLocked()
		job.mu.Unlock()
	}()
	defer cleanup()

	timeoutTimer := time.NewTimer(timeout)
	defer timeoutTimer.Stop()

	var idleTicker *time.Ticker
	var idleCh <-chan time.Time
	if idleTimeout > 0 {
		interval := idleTimeout / 2
		if interval > 5*time.Second {
			interval = 5 * time.Second
		}
		if interval < 20*time.Millisecond {
			interval = 20 * time.Millisecond
		}
		idleTicker = time.NewTicker(interval)
		defer idleTicker.Stop()
		idleCh = idleTicker.C
	}

	stalledNotified := false

	for {
		select {
		case waitErr := <-waitCh:
			written, trunc, _ := job.logWriter.stats()
			job.logWriter.Close()
			job.proc.Close()
			code := 0
			if waitErr != nil {
				var exitErr *exec.ExitError
				if errors.As(waitErr, &exitErr) {
					code = exitErr.ExitCode()
				} else {
					code = -1
				}
			}
			job.mu.Lock()
			job.logBytes = written
			job.truncated = trunc
			if job.finishedAt.IsZero() {
				job.finishedAt = time.Now()
			}
			job.exitCode = &code
			shouldNotify := false
			switch {
			case job.shuttingDown:
				job.status = "interrupted"
			case job.killedByUser:
				job.status = "killed"
				shouldNotify = job.notify && !job.terminalNotified
			case code == 0:
				job.status = "done"
				shouldNotify = job.notify && !job.terminalNotified
			default:
				job.status = "failed"
				shouldNotify = job.notify && !job.terminalNotified
			}
			if shouldNotify {
				job.terminalNotified = true
			}
			job.closeDoneLocked()
			job.mu.Unlock()
			m.save()

			if shouldNotify {
				evt := m.enqueueOutboxForJob(job)
				m.wg.Add(1)
				go m.deliverOutboxEvent(job, evt, time.Now().Add(m.notifyTTL))
			}
			return

		case <-timeoutTimer.C:
			_ = job.proc.Kill()
			select {
			case <-waitCh:
			case <-time.After(2 * time.Second):
			}
			written, trunc, _ := job.logWriter.stats()
			job.logWriter.Close()
			job.proc.Close()
			code := -1
			job.mu.Lock()
			job.logBytes = written
			job.truncated = trunc
			if job.finishedAt.IsZero() {
				job.finishedAt = time.Now()
			}
			job.exitCode = &code
			shouldNotify := false
			switch {
			case job.shuttingDown:
				job.status = "interrupted"
			case job.killedByUser:
				job.status = "killed"
				shouldNotify = job.notify && !job.terminalNotified
			default:
				job.status = "timeout"
				shouldNotify = job.notify && !job.terminalNotified
			}
			if shouldNotify {
				job.terminalNotified = true
			}
			job.closeDoneLocked()
			job.mu.Unlock()
			m.save()

			if shouldNotify {
				evt := m.enqueueOutboxForJob(job)
				m.wg.Add(1)
				go m.deliverOutboxEvent(job, evt, time.Now().Add(m.notifyTTL))
			}
			return

		case <-idleCh:
			if stalledNotified {
				continue
			}
			_, _, lastOut := job.logWriter.stats()
			if time.Since(lastOut) >= idleTimeout {
				stalledNotified = true
				job.mu.Lock()
				job.stalled = true
				shouldNotify := job.notify && job.status == "running"
				job.mu.Unlock()
				m.save()
				if shouldNotify {
					m.wg.Add(1)
					go m.deliverNotification(job, true)
				}
			}
		}
	}
}

func (m *JobManager) Get(id string) (JobSnapshot, bool) {
	m.ensureLoaded()
	m.mu.Lock()
	job, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return JobSnapshot{}, false
	}
	return job.snapshot(), true
}

// Wait blocks until the job transitions to a terminal state (done, failed,
// timeout, killed, interrupted) or timeout elapses. When timeout <= 0, it
// checks immediately without blocking. Returns (snapshot, finished).
func (m *JobManager) Wait(id string, timeout time.Duration) (JobSnapshot, bool) {
	m.ensureLoaded()
	m.mu.Lock()
	job, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return JobSnapshot{}, false
	}
	if job.doneCh == nil {
		snap := job.snapshot()
		return snap, snap.Status != "running"
	}
	select {
	case <-job.doneCh:
		return job.snapshot(), true
	default:
	}
	if timeout <= 0 {
		snap := job.snapshot()
		return snap, snap.Status != "running"
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-job.doneCh:
		return job.snapshot(), true
	case <-timer.C:
		select {
		case <-job.doneCh:
			return job.snapshot(), true
		default:
			return job.snapshot(), false
		}
	}
}

// MarkAutoDetached atomically transitions a still-running sync job to
// mode="auto_detached" and sets completion notification preferences. If the
// job already transitioned to a terminal state before the lock was acquired,
// it returns (snapshot, false) without modifying mode or notification state —
// preventing duplicate or lost notifications during muse.exec auto-detach.
func (m *JobManager) MarkAutoDetached(id string, notify bool) (JobSnapshot, bool) {
	m.ensureLoaded()
	m.mu.Lock()
	job, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return JobSnapshot{}, false
	}
	job.mu.Lock()
	if job.status != "running" {
		job.mu.Unlock()
		return job.snapshot(), false
	}
	job.mode = JobModeAutoDetached
	job.notify = notify
	if notify {
		if job.notifyStatus == "" || job.notifyStatus == "disabled" {
			job.notifyStatus = "pending"
		}
		job.notifyWarning = sess.NotifyWarningFor(true, job.notifySession)
	} else {
		job.notifyStatus = "disabled"
		job.notifyWarning = ""
	}
	job.mu.Unlock()
	m.save()
	if notify {
		m.validateNotifyTargetAsync(job)
	}
	return job.snapshot(), true
}

func (m *JobManager) List(projectFilter, statusFilter string) []JobSnapshot {
	return m.ListFiltered(projectFilter, statusFilter, "")
}

func (m *JobManager) ListFiltered(projectFilter, statusFilter, modeFilter string) []JobSnapshot {
	m.ensureLoaded()
	m.mu.Lock()
	jobs := make([]*managedJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		jobs = append(jobs, j)
	}
	m.mu.Unlock()

	modeFilter = strings.TrimSpace(modeFilter)
	var out []JobSnapshot
	for _, j := range jobs {
		snap := j.snapshot()
		if projectFilter != "" && !cfg.SamePath(snap.Project, projectFilter) {
			continue
		}
		if statusFilter != "" && !strings.EqualFold(snap.Status, statusFilter) {
			continue
		}
		if modeFilter != "" && !strings.EqualFold(effectiveJobMode(snap.Mode), modeFilter) {
			continue
		}
		out = append(out, snap)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt > out[j].StartedAt })
	return out
}

// ClearFinished deletes finished jobs (status != "running") matching project
// and filter ("bg"|"all"|"running"|"failed"|"done"), removes their log files,
// and atomically persists jobs.json.
func (m *JobManager) ClearFinished(project, filter string) int {
	m.ensureLoaded()
	f := strings.ToLower(strings.TrimSpace(filter))
	if f == JobFilterRunning {
		return 0
	}
	m.mu.Lock()
	cleared := 0
	var logPaths []string
	for id, j := range m.jobs {
		j.mu.Lock()
		status := j.status
		mode := j.mode
		stalled := j.stalled
		proj := j.projectRoot
		logPath := j.logPath
		j.mu.Unlock()
		if status == "running" {
			continue
		}
		if project != "" && !cfg.SamePath(proj, project) {
			continue
		}
		if !MatchesJobFilter(status, mode, stalled, f) {
			continue
		}
		delete(m.jobs, id)
		if logPath != "" {
			logPaths = append(logPaths, logPath)
		}
		cleared++
	}
	m.mu.Unlock()
	if cleared > 0 {
		for _, p := range logPaths {
			_ = os.Remove(p)
		}
		m.save()
	}
	return cleared
}

// RunningCount returns the number of currently running jobs.
func (m *JobManager) RunningCount() int {
	m.ensureLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, j := range m.jobs {
		j.mu.Lock()
		if j.status == "running" {
			n++
		}
		j.mu.Unlock()
	}
	return n
}

func (m *JobManager) Kill(id string) (JobSnapshot, error) {
	snap, _, err := m.KillWithOutcome(id)
	return snap, err
}

// KillWithOutcome terminates a running job and its process tree, returning
// outcome: "killed", "already_finished", or "kill_timeout".
func (m *JobManager) KillWithOutcome(id string) (JobSnapshot, string, error) {
	m.ensureLoaded()
	m.mu.Lock()
	job, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return JobSnapshot{}, "", fmt.Errorf("job not found: %s", id)
	}
	job.mu.Lock()
	running := job.status == "running"
	if running {
		job.killedByUser = true
	}
	proc := job.proc
	job.mu.Unlock()
	if !running {
		return job.snapshot(), "already_finished", nil
	}
	outcome := "killed"
	if proc != nil {
		_ = proc.Kill()
		select {
		case <-job.doneCh:
		case <-time.After(3 * time.Second):
			outcome = "kill_timeout"
		}
	}
	return job.snapshot(), outcome, nil
}

type JobReadResult struct {
	JobID      string `json:"job_id"`
	Status     string `json:"status"`
	Offset     int64  `json:"offset"`
	NextOffset int64  `json:"next_offset"`
	TotalBytes int64  `json:"total_bytes"`
	EOF        bool   `json:"eof"`
	Content    string `json:"content"`
}

func (m *JobManager) ReadLog(id string, offset int64, limit int, tailLines int) (JobReadResult, error) {
	m.ensureLoaded()
	m.mu.Lock()
	job, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return JobReadResult{}, fmt.Errorf("job not found: %s", id)
	}
	snap := job.snapshot()
	if !cfg.IsWithinRoot(filepath.Clean(m.stateDir()), filepath.Clean(snap.LogPath)) {
		return JobReadResult{}, fmt.Errorf("invalid job log path for %s", id)
	}
	if limit <= 0 {
		limit = jobReadDefaultBytes
	}
	if limit > jobReadMaxBytes {
		limit = jobReadMaxBytes
	}

	f, err := os.Open(snap.LogPath)
	if err != nil {
		return JobReadResult{}, fmt.Errorf("open job log: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return JobReadResult{}, err
	}
	total := info.Size()

	// Tail mode when caller did not request an explicit byte offset.
	if tailLines > 0 && offset < 0 {
		start := total - int64(limit)
		if start < 0 {
			start = 0
		}
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return JobReadResult{}, err
		}
		buf := make([]byte, total-start)
		n, _ := io.ReadFull(f, buf)
		buf = buf[:n]
		lines := strings.Split(strings.TrimRight(string(buf), "\r\n"), "\n")
		if len(lines) > tailLines {
			lines = lines[len(lines)-tailLines:]
		}
		content := strings.Join(lines, "\n")
		if total == 0 {
			content = ""
		}
		return JobReadResult{
			JobID:      snap.JobID,
			Status:     snap.Status,
			Offset:     start,
			NextOffset: total,
			TotalBytes: total,
			EOF:        true,
			Content:    cfg.RedactSensitiveOutput(content),
		}, nil
	}

	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return JobReadResult{}, err
	}
	buf := make([]byte, limit)
	n, readErr := f.Read(buf)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return JobReadResult{}, readErr
	}
	next := offset + int64(n)
	return JobReadResult{
		JobID:      snap.JobID,
		Status:     snap.Status,
		Offset:     offset,
		NextOffset: next,
		TotalBytes: total,
		EOF:        next >= total,
		Content:    cfg.RedactSensitiveOutput(string(buf[:n])),
	}, nil
}

func (m *JobManager) StopAll() {
	m.stopOnce.Do(func() { close(m.stopCh) })
	m.mu.Lock()
	jobs := make([]*managedJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		jobs = append(jobs, j)
	}
	m.mu.Unlock()
	now := time.Now()
	changed := false
	var procs []*procHandle
	for _, j := range jobs {
		j.mu.Lock()
		running := j.status == "running"
		if running {
			j.shuttingDown = true
			j.killedByUser = true
			j.status = "interrupted"
			j.finishedAt = now
			changed = true
			if j.proc != nil {
				procs = append(procs, j.proc)
			}
		}
		j.mu.Unlock()
	}
	if changed {
		m.save()
	}
	for _, proc := range procs {
		_ = proc.Kill()
	}
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

// SetRetention configures an override for finished-job retention duration and
// max retained count. Zero or negative values fall back to split bucket
// defaults (sync: 2h/40, background/auto_detached/legacy: 7d/64).
func (m *JobManager) SetRetention(dur time.Duration, maxRetained int) {
	m.mu.Lock()
	m.retainDuration = dur
	m.maxRetained = maxRetained
	m.mu.Unlock()
}

func (m *JobManager) pruneLocked(now time.Time) bool {
	syncDur, syncMax := syncJobRetainDuration, syncJobMaxRetained
	bgDur, bgMax := bgJobRetainDuration, bgJobMaxRetained
	if m.retainDuration > 0 {
		syncDur, bgDur = m.retainDuration, m.retainDuration
	}
	if m.maxRetained > 0 {
		syncMax, bgMax = m.maxRetained, m.maxRetained
	}
	type fin struct {
		id      string
		at      time.Time
		logPath string
	}
	pruned := false
	pruneBucket := func(items []fin, maxAge time.Duration, maxRet int) {
		var kept []fin
		for _, it := range items {
			if now.Sub(it.at) > maxAge {
				delete(m.jobs, it.id)
				if it.logPath != "" {
					_ = os.Remove(it.logPath)
				}
				pruned = true
				continue
			}
			kept = append(kept, it)
		}
		if len(kept) <= maxRet {
			return
		}
		sort.Slice(kept, func(i, j int) bool { return kept[i].at.Before(kept[j].at) })
		for i := 0; i < len(kept)-maxRet; i++ {
			delete(m.jobs, kept[i].id)
			if kept[i].logPath != "" {
				_ = os.Remove(kept[i].logPath)
			}
			pruned = true
		}
	}

	var syncFin, bgFin []fin
	for id, j := range m.jobs {
		j.mu.Lock()
		done := j.status != "running" && !j.finishedAt.IsZero()
		finAt := j.finishedAt
		logPath := j.logPath
		mode := j.mode
		j.mu.Unlock()
		if !done {
			continue
		}
		it := fin{id: id, at: finAt, logPath: logPath}
		if effectiveJobMode(mode) == JobModeSync {
			syncFin = append(syncFin, it)
		} else {
			bgFin = append(bgFin, it)
		}
	}
	pruneBucket(syncFin, syncDur, syncMax)
	pruneBucket(bgFin, bgDur, bgMax)
	return pruned
}

func formatJobEventMessage(snap JobSnapshot, tail string, stalled bool) string {
	status := snap.Status
	if stalled {
		status = "stalled"
	}
	exitStr := "-"
	if snap.ExitCode != nil {
		exitStr = fmt.Sprintf("%d", *snap.ExitCode)
	}
	dur := (time.Duration(snap.DurationMs) * time.Millisecond).Round(100 * time.Millisecond)
	proj := filepath.Base(snap.Project)
	if proj == "" || proj == "." {
		proj = snap.Project
	}
	parts := []string{
		"[MUSE-JOB-EVENT]",
		"job=" + snap.JobID,
		"status=" + status,
		"exit=" + exitStr,
		"duration=" + dur.String(),
		"project=" + proj,
	}
	if snap.Label != "" {
		parts = append(parts, "label="+strings.Join(strings.Fields(snap.Label), "_"))
	}
	parts = append(parts, "log="+snap.LogPath)
	msg := strings.Join(parts, " ")
	if compact := compactTailPreview(cfg.RedactSensitiveOutput(tail)); compact != "" {
		msg += " | tail: " + compact
	}
	return msg
}

func compactTailPreview(raw string) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	var kept []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			kept = append(kept, line)
		}
	}
	if len(kept) == 0 {
		return ""
	}
	if len(kept) > jobTailPreviewLines {
		kept = kept[len(kept)-jobTailPreviewLines:]
	}
	joined := strings.Join(kept, " \\n ")
	if r := []rune(joined); len(r) > jobTailPreviewMaxRune {
		joined = "…" + string(r[len(r)-jobTailPreviewMaxRune:])
	}
	return joined
}

func readJobTail(logPath string, maxBytes int64) string {
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return ""
	}
	start := info.Size() - maxBytes
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(f, maxBytes))
	return string(bytes.TrimSpace(b))
}

func (m *JobManager) deliverNotification(job *managedJob, stalled bool) {
	defer m.wg.Done()
	select {
	case <-m.stopCh:
		return
	default:
	}
	snap := job.snapshot()
	tail := readJobTail(snap.LogPath, 4096)
	text := formatJobEventMessage(snap, tail, stalled)

	notify := m.notifyFn
	if notify == nil {
		notify = m.defaultNotify
	}

	deadline := time.Now().Add(m.notifyTTL)
	attempt := 0
	for {
		select {
		case <-m.stopCh:
			return
		default:
		}
		err := notify(snap.Project, job.notifySession, text)
		select {
		case <-m.stopCh:
			return
		default:
		}
		if err == nil {
			if !stalled {
				job.mu.Lock()
				job.notifyStatus = "sent"
				job.notifyError = ""
				job.mu.Unlock()
				m.save()
			}
			Audit("job.notify "+snap.JobID+" "+snap.Status, nil)
			return
		}
		if stalled {
			// Stall alerts are best-effort once; do not retry stale warnings.
			Audit("job.notify "+snap.JobID+" stalled", err)
			return
		}
		if time.Now().After(deadline) {
			job.mu.Lock()
			job.notifyStatus = "expired"
			job.notifyError = err.Error()
			job.mu.Unlock()
			m.save()
			Audit("job.notify "+snap.JobID+" expired", err)
			return
		}
		job.mu.Lock()
		job.notifyStatus = "failed"
		job.notifyError = err.Error()
		job.mu.Unlock()
		m.save()

		delay := 5 * time.Second
		if len(m.retryDelays) > 0 {
			idx := attempt
			if idx >= len(m.retryDelays) {
				idx = len(m.retryDelays) - 1
			}
			delay = m.retryDelays[idx]
		}
		attempt++
		select {
		case <-m.stopCh:
			return
		case <-time.After(delay):
		}
	}
}

func (m *JobManager) getSender(projectRoot string) *sess.GatewaySender {
	m.senderMu.Lock()
	defer m.senderMu.Unlock()
	if m.sender == nil {
		m.sender = &sess.GatewaySender{AgentsProject: projectRoot}
	}
	return m.sender
}

// validateNotifyTargetAsync resolves a non-empty notify_session in
// the background and records a warning when it matches no known
// session, instead of silently treating a typo as a raw session id
// at delivery time. The job itself is never blocked or failed by
// this check; delivery still falls back to the raw value.
func (m *JobManager) validateNotifyTargetAsync(job *managedJob) {
	if m.notifyFn != nil || !job.notify {
		return // test hook or notify off: nothing to resolve
	}
	target := strings.TrimSpace(job.notifySession)
	if target == "" || strings.EqualFold(target, "main") {
		return
	}
	go func() {
		if _, err := sess.LoadCookiesOrErr(); err != nil {
			return // cannot resolve offline; delivery reports its own error
		}
		if _, err := m.getSender(job.projectRoot).ResolveSession(target, false); err != nil {
			job.mu.Lock()
			job.notifyWarning = "notify_session " + target + " matches no known session; it will be treated as a raw session id"
			job.mu.Unlock()
			m.save()
		}
	}()
}

// defaultNotify wakes the cloud Muse Agent session via GatewaySender
// (fire-and-forget, never opens a browser login).
func (m *JobManager) defaultNotify(projectRoot, sessionTarget, text string) error {
	if _, err := sess.LoadCookiesOrErr(); err != nil {
		return err
	}
	s := m.getSender(projectRoot)
	var sessionID string
	switch {
	case sessionTarget == "main":
		sessionID = ""
	case sessionTarget != "":
		s2, err := s.ResolveSession(sessionTarget, false)
		if err == nil {
			sessionID = s2.ID
		} else {
			// Allow callers to pass a raw session_id directly.
			sessionID = sessionTarget
		}
	default:
		if id, title, ok := cfg.FreshProjectSession(projectRoot); ok {
			sessionID = id
			s.RegisterSessionBinding(sess.Session{ID: id, Title: title, IsThread: true}, func(ns sess.Session) {
				cfg.SetProjectSession(projectRoot, cfg.SessionBinding{ID: ns.ID, Title: ns.Title, IsThread: ns.IsThread})
			})
		} else {
			s2, err := s.ResolveProjectSessionFor(projectRoot)
			if err != nil {
				return err
			}
			sessionID = s2.ID
		}
	}
	return s.SendFireAndForgetIn(sessionID, text)
}

func HandleAdminJobs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":   true,
		"jobs": DefaultJobManager.ListFiltered(r.URL.Query().Get("project"), r.URL.Query().Get("status"), r.URL.Query().Get("mode")),
	})
}

// HandleAdminJobKill handles POST /admin/jobs/{id}/kill on the local admin listener.
func HandleAdminJobKill(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/admin/jobs/")
	id, ok := strings.CutSuffix(rest, "/kill")
	id = strings.TrimSpace(id)
	if !ok || !isValidJobID(id) {
		http.Error(w, "bad request: expected /admin/jobs/{job_id}/kill", http.StatusBadRequest)
		return
	}
	snap, outcome, err := DefaultJobManager.KillWithOutcome(id)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	Audit("admin.job_kill "+id+" "+outcome, nil)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"outcome": outcome,
		"job":     snap,
	})
}
