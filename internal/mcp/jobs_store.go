package mcp

// Disk persistence for the native job harness (jobs.json inside MUSE_HOME/jobs
// or the manager's configured logDir). Preserves completed job metadata, log
// paths, and pending/failed terminal notifications across daemon restarts and
// `muse update`, marks previously running jobs as "interrupted", expires stale
// notifications past notifyTTL, and cleans up orphaned job-*.log files.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	cfg "muse/internal/config"
)

const (
	JobStoreFileName = "jobs.json"
	JobStoreVersion  = 1
)

type PersistedJobStore struct {
	Version int            `json:"version"`
	Jobs    []PersistedJob `json:"jobs"`
}

type PersistedJob struct {
	JobID            string            `json:"job_id"`
	Mode             string            `json:"mode,omitempty"`
	Label            string            `json:"label,omitempty"`
	Command          string            `json:"command,omitempty"`
	Reason           string            `json:"reason,omitempty"`
	Scope            string            `json:"scope,omitempty"`
	Risk             string            `json:"risk,omitempty"`
	Expected         string            `json:"expected,omitempty"`
	JobName          string            `json:"job_name,omitempty"`
	Params           map[string]string `json:"params,omitempty"`
	Cwd              string            `json:"cwd,omitempty"`
	PolicyHash       string            `json:"policy_hash,omitempty"`
	SealedSHA256     string            `json:"sealed_sha256,omitempty"`
	ApprovalID       string            `json:"approval_id,omitempty"`
	OpHash           string            `json:"op_hash,omitempty"`
	TriggerSource    string            `json:"trigger_source,omitempty"`
	Project          string            `json:"project"`
	Status           string `json:"status"`
	PID              int    `json:"pid"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	StartedAt        string `json:"started_at"`
	FinishedAt       string `json:"finished_at,omitempty"`
	LogPath          string `json:"log_path"`
	LogBytes         int64  `json:"log_bytes"`
	Truncated        bool   `json:"truncated,omitempty"`
	Stalled          bool   `json:"stalled,omitempty"`
	Notify           bool   `json:"notify"`
	NotifySession    string `json:"notify_session,omitempty"`
	NotifyStatus     string `json:"notify_status,omitempty"`
	NotifyError      string `json:"notify_error,omitempty"`
	NotifyWarning    string `json:"notify_warning,omitempty"`
	TerminalNotified bool   `json:"terminal_notified,omitempty"`
}

func copyStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func isValidJobID(id string) bool {
	if !strings.HasPrefix(id, "job-") {
		return false
	}
	hexPart := strings.TrimPrefix(id, "job-")
	if len(hexPart) == 0 {
		return false
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (m *JobManager) stateDirLocked() string {
	if m.logDir != "" {
		return m.logDir
	}
	return filepath.Join(cfg.MuseHomeDir(), "jobs")
}

func (m *JobManager) stateDir() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stateDirLocked()
}

// Init binds the job manager to dir (usually MUSE_HOME/jobs), resets stopped
// state if reinitializing within the same process, and loads persisted jobs.
func (m *JobManager) Init(dir string) {
	m.mu.Lock()
	if dir != "" {
		m.logDir = dir
	}
	select {
	case <-m.stopCh:
		m.stopCh = make(chan struct{})
		m.stopOnce = sync.Once{}
	default:
	}
	m.loadedDir = ""
	m.mu.Unlock()
	m.ensureLoaded()
}

func (m *JobManager) ensureLoaded() {
	m.mu.Lock()
	dir := m.stateDirLocked()
	already := m.loadedDir == dir
	m.mu.Unlock()
	if already {
		return
	}
	m.loadFromDisk(dir)
}

func (m *JobManager) loadFromDisk(dir string) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	now := time.Now()
	var store PersistedJobStore
	storePath := filepath.Join(dir, JobStoreFileName)
	data, err := os.ReadFile(storePath)
	hasStore := err == nil
	if hasStore {
		_ = json.Unmarshal(data, &store)
	}

	dirty := false
	m.mu.Lock()
	if m.loadedDir == dir {
		m.mu.Unlock()
		return
	}
	if m.logDir == "" && m.loadedDir != "" && m.loadedDir != dir {
		m.jobs = map[string]*managedJob{}
	}

	for _, pj := range store.Jobs {
		if !isValidJobID(pj.JobID) {
			dirty = true
			continue
		}
		if _, exists := m.jobs[pj.JobID]; exists {
			continue
		}
		logPath := pj.LogPath
		cleanDir := filepath.Clean(dir)
		expectedLog := filepath.Join(cleanDir, pj.JobID+".log")
		if logPath == "" || !cfg.IsWithinRoot(cleanDir, filepath.Clean(logPath)) || filepath.Base(logPath) != pj.JobID+".log" {
			logPath = expectedLog
			dirty = true
		}

		startedAt, _ := time.Parse(time.RFC3339, pj.StartedAt)
		if startedAt.IsZero() {
			startedAt = now
		}
		var finishedAt time.Time
		if pj.FinishedAt != "" {
			finishedAt, _ = time.Parse(time.RFC3339, pj.FinishedAt)
		}

		logBytes := pj.LogBytes
		if info, statErr := os.Stat(logPath); statErr == nil && !info.IsDir() {
			logBytes = info.Size()
		}

		status := pj.Status
		notifyStatus := pj.NotifyStatus
		notifyError := pj.NotifyError
		if status == "running" {
			status = "interrupted"
			if finishedAt.IsZero() {
				finishedAt = now
			}
			dirty = true
		}
		if pj.Notify && (notifyStatus == "pending" || notifyStatus == "failed") {
			ref := finishedAt
			if ref.IsZero() {
				ref = startedAt
			}
			if now.Sub(ref) > m.notifyTTL {
				notifyStatus = "expired"
				notifyError = "expired across daemon restart"
				dirty = true
			}
		}

		doneCh := make(chan struct{})
		close(doneCh)

		var exitCode *int
		if pj.ExitCode != nil {
			c := *pj.ExitCode
			exitCode = &c
		}

		m.jobs[pj.JobID] = &managedJob{
			id:               pj.JobID,
			mode:             pj.Mode,
			label:            pj.Label,
			command:          pj.Command,
			reason:           pj.Reason,
			scope:            pj.Scope,
			risk:             pj.Risk,
			expected:         pj.Expected,
			jobName:          pj.JobName,
			params:           copyStringMap(pj.Params),
			cwd:              pj.Cwd,
			policyHash:       pj.PolicyHash,
			sealedSHA256:     pj.SealedSHA256,
			approvalID:       pj.ApprovalID,
			opHash:           pj.OpHash,
			triggerSource:    pj.TriggerSource,
			projectRoot:      pj.Project,
			status:           status,
			pid:              pj.PID,
			exitCode:         exitCode,
			startedAt:        startedAt,
			finishedAt:       finishedAt,
			logPath:          logPath,
			logBytes:         logBytes,
			truncated:        pj.Truncated,
			stalled:          pj.Stalled,
			notify:           pj.Notify,
			notifySession:    pj.NotifySession,
			notifyStatus:     notifyStatus,
			notifyError:      notifyError,
			notifyWarning:    pj.NotifyWarning,
			terminalNotified: pj.TerminalNotified,
			doneCh:           doneCh,
			doneClosed:       true,
		}
	}

	m.loadedDir = dir
	m.outbox = NewOutboxStore(dir)
	pruned := m.pruneLocked(now)

	// Clean up orphaned job-*.log files not tracked in m.jobs.
	if entries, rerr := os.ReadDir(dir); rerr == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.HasPrefix(name, "job-") || !strings.HasSuffix(name, ".log") {
				continue
			}
			id := strings.TrimSuffix(name, ".log")
			if !isValidJobID(id) {
				continue
			}
			if _, ok := m.jobs[id]; !ok {
				_ = os.Remove(filepath.Join(dir, name))
			}
		}
	}

	var jobsCopy []*managedJob
	if dirty || pruned {
		jobsCopy = make([]*managedJob, 0, len(m.jobs))
		for _, j := range m.jobs {
			jobsCopy = append(jobsCopy, j)
		}
	}
	m.mu.Unlock()

	if dirty || pruned {
		_ = saveJobsSnapshot(dir, jobsCopy)
	}
}

func snapshotPersistedJob(j *managedJob) PersistedJob {
	j.mu.Lock()
	written, trunc := j.logBytes, j.truncated
	lw := j.logWriter
	pj := PersistedJob{
		JobID:            j.id,
		Mode:             j.mode,
		Label:            j.label,
		Command:          j.command,
		Reason:           j.reason,
		Scope:            j.scope,
		Risk:             j.risk,
		Expected:         j.expected,
		JobName:          j.jobName,
		Params:           copyStringMap(j.params),
		Cwd:              j.cwd,
		PolicyHash:       j.policyHash,
		SealedSHA256:     j.sealedSHA256,
		ApprovalID:       j.approvalID,
		OpHash:           j.opHash,
		TriggerSource:    j.triggerSource,
		Project:          j.projectRoot,
		Status:           j.status,
		PID:              j.pid,
		StartedAt:        j.startedAt.Format(time.RFC3339),
		LogPath:          j.logPath,
		LogBytes:         written,
		Truncated:        trunc,
		Stalled:          j.stalled,
		Notify:           j.notify,
		NotifySession:    j.notifySession,
		NotifyStatus:     j.notifyStatus,
		NotifyError:      j.notifyError,
		NotifyWarning:    j.notifyWarning,
		TerminalNotified: j.terminalNotified,
	}
	if j.exitCode != nil {
		c := *j.exitCode
		pj.ExitCode = &c
	}
	if !j.finishedAt.IsZero() {
		pj.FinishedAt = j.finishedAt.Format(time.RFC3339)
	}
	j.mu.Unlock()

	if lw != nil {
		lwWritten, lwTrunc, _ := lw.stats()
		pj.LogBytes = lwWritten
		pj.Truncated = lwTrunc
	}
	return pj
}

func saveJobsSnapshot(dir string, jobs []*managedJob) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	items := make([]PersistedJob, 0, len(jobs))
	for _, j := range jobs {
		items = append(items, snapshotPersistedJob(j))
	}
	data, err := json.MarshalIndent(PersistedJobStore{
		Version: JobStoreVersion,
		Jobs:    items,
	}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, JobStoreFileName), data, 0o600)
}

func (m *JobManager) save() {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	m.mu.Lock()
	dir := m.stateDirLocked()
	jobs := make([]*managedJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		jobs = append(jobs, j)
	}
	m.mu.Unlock()

	_ = saveJobsSnapshot(dir, jobs)
}

// ResumeNotifications retries pending or failed terminal notifications that
// survived a daemon restart, expiring any that exceeded notifyTTL.
func (m *JobManager) ResumeNotifications() {
	m.ensureLoaded()
	now := time.Now()

	m.mu.Lock()
	jobs := make([]*managedJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		jobs = append(jobs, j)
	}
	m.mu.Unlock()

	var toNotify []*managedJob
	expiredAny := false
	for _, j := range jobs {
		j.mu.Lock()
		eligible := j.status != "running" && j.notify && (j.notifyStatus == "pending" || j.notifyStatus == "failed")
		if !eligible {
			j.mu.Unlock()
			continue
		}
		ref := j.finishedAt
		if ref.IsZero() {
			ref = j.startedAt
		}
		if now.Sub(ref) > m.notifyTTL {
			j.notifyStatus = "expired"
			j.notifyError = "expired across daemon restart"
			expiredAny = true
			j.mu.Unlock()
			continue
		}
		j.terminalNotified = true
		j.mu.Unlock()
		toNotify = append(toNotify, j)
	}

	if expiredAny {
		m.save()
	}
	for _, j := range toNotify {
		j.mu.Lock()
		ref := j.finishedAt
		if ref.IsZero() {
			ref = j.startedAt
		}
		j.mu.Unlock()
		evt := m.enqueueOutboxForJob(j)
		m.wg.Add(1)
		go m.deliverOutboxEvent(j, evt, ref.Add(m.notifyTTL))
	}
	m.ResumeOutbox()
}
