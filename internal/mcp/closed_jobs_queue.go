package mcp

// Persisted FIFO daemon queue and durable Outbox integration on JobManager.
// Kept in a dedicated file so jobs.go remains concise and readable.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (m *JobManager) outboxStore() *OutboxStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.outbox == nil {
		m.outbox = NewOutboxStore(m.stateDirLocked())
	} else {
		m.outbox.SetDir(m.stateDirLocked())
	}
	return m.outbox
}

func (m *JobManager) loadQueueLocked(dir string) {
	items := loadQueueFromDisk(dir)
	m.queue = items
}

func (m *JobManager) saveQueueLocked(dir string) {
	_ = saveQueueToDisk(dir, m.queue)
}

func (m *JobManager) queuedSnapshot(e QueuedJobEntry, dir string) JobSnapshot {
	return JobSnapshot{
		JobID:         e.JobID,
		Label:         e.Label,
		JobName:       e.JobName,
		Params:        copyStringMap(e.Params),
		Cwd:           e.Cwd,
		PolicyHash:    e.PolicyHash,
		SealedSHA256:  e.SealedSHA256,
		ApprovalID:    e.ApprovalID,
		OpHash:        e.OpHash,
		TriggerSource: e.TriggerSource,
		Project:       e.Project,
		Status:        "queued",
		StartedAt:     e.QueuedAt,
		LogPath:       filepath.Join(dir, e.JobID+".log"),
		Notify:        e.Notify,
		NotifySession: e.NotifySession,
		NotifyStatus:  "pending",
	}
}

// StartOrEnqueue starts the job immediately when under max_concurrent_jobs
// (or maxConcurrent <= 0), otherwise appends it to the persisted FIFO queue.
func (m *JobManager) StartOrEnqueue(spec JobSpec, maxConcurrent int) (JobSnapshot, error) {
	m.ensureLoaded()
	if maxConcurrent <= 0 {
		return m.Start(spec)
	}
	m.mu.Lock()
	running := 0
	for _, j := range m.jobs {
		j.mu.Lock()
		if j.status == "running" {
			running++
		}
		j.mu.Unlock()
	}
	if running < maxConcurrent && len(m.queue) == 0 {
		m.mu.Unlock()
		return m.Start(spec)
	}
	id := generateJobID()
	entry := QueuedJobEntry{
		JobID:         id,
		Label:         strings.TrimSpace(spec.Label),
		JobName:       strings.TrimSpace(spec.JobName),
		Argv:          append([]string(nil), spec.Exec.Argv...),
		Command:       spec.Exec.Command,
		Shell:         spec.Exec.Shell,
		Stdin:         spec.Exec.Stdin,
		Cwd:           strings.TrimSpace(spec.Cwd),
		Env:           append([]string(nil), spec.Exec.Env...),
		ReplaceEnv:    spec.Exec.ReplaceEnv,
		Params:        copyStringMap(spec.Params),
		Project:       spec.ProjectRoot,
		PolicyHash:    strings.TrimSpace(spec.PolicyHash),
		SealedSHA256:  strings.TrimSpace(spec.SealedSHA256),
		ApprovalID:    strings.TrimSpace(spec.ApprovalID),
		OpHash:        strings.TrimSpace(spec.OpHash),
		TriggerSource: strings.TrimSpace(spec.TriggerSource),
		TimeoutMs:     spec.Timeout.Milliseconds(),
		IdleTimeoutMs: spec.IdleTimeout.Milliseconds(),
		Notify:        spec.Notify,
		NotifySession: strings.TrimSpace(spec.NotifySession),
		QueuedAt:      time.Now().UTC().Format(time.RFC3339),
	}
	dir := m.stateDirLocked()
	m.queue = append(m.queue, entry)
	m.maxConcurrent = maxConcurrent
	m.saveQueueLocked(dir)
	m.mu.Unlock()
	return m.queuedSnapshot(entry, dir), nil
}

// CancelQueued removes a queued job by ID before execution starts.
func (m *JobManager) CancelQueued(id string) (JobSnapshot, bool) {
	m.ensureLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	dir := m.stateDirLocked()
	for i, e := range m.queue {
		if e.JobID == id {
			m.queue = append(m.queue[:i], m.queue[i+1:]...)
			m.saveQueueLocked(dir)
			snap := m.queuedSnapshot(e, dir)
			snap.Status = "killed"
			snap.FinishedAt = time.Now().UTC().Format(time.RFC3339)
			return snap, true
		}
	}
	return JobSnapshot{}, false
}

// ListQueued returns a copy of waiting FIFO queue entries.
func (m *JobManager) ListQueued() []QueuedJobEntry {
	m.ensureLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]QueuedJobEntry, len(m.queue))
	copy(out, m.queue)
	return out
}

// SetMaxConcurrent updates the concurrency ceiling used when draining the FIFO queue.
func (m *JobManager) SetMaxConcurrent(n int) {
	m.mu.Lock()
	m.maxConcurrent = n
	m.mu.Unlock()
	m.drainQueue()
}

// drainQueue dispatches waiting FIFO entries whenever running < maxConcurrent.
// Queued closed jobs whose SealedSHA256 no longer matches the active sealed
// snapshot are rejected instead of executing stale templates.
func (m *JobManager) drainQueue() {
	m.ensureLoaded()
	for {
		m.mu.Lock()
		if len(m.queue) == 0 {
			m.mu.Unlock()
			return
		}
		limit := m.maxConcurrent
		if limit > 0 {
			running := 0
			for _, j := range m.jobs {
				j.mu.Lock()
				if j.status == "running" {
					running++
				}
				j.mu.Unlock()
			}
			if running >= limit {
				m.mu.Unlock()
				return
			}
		}
		entry := m.queue[0]
		m.queue = m.queue[1:]
		dir := m.stateDirLocked()
		m.saveQueueLocked(dir)
		m.mu.Unlock()

		// Integrity gate: refuse to run queued closed jobs if sealed hash changed.
		if entry.SealedSHA256 != "" {
			_, st, curSHA := DefaultApprovalGate.ActiveClosedJobsPolicyWithSeal()
			if st != ClosedJobsStatusSealed || !strings.EqualFold(curSHA, entry.SealedSHA256) {
				m.recordRejectedQueuedJob(entry, fmt.Sprintf("sealed hash changed before dispatch (want %s, got %s/%s)", entry.SealedSHA256, st, curSHA))
				continue
			}
		}

		dir = entry.Cwd
		if dir == "" {
			dir = entry.Project
		}
		spec := JobSpec{
			Exec: ExecSpec{
				Argv:       entry.Argv,
				Command:    entry.Command,
				Shell:      entry.Shell,
				Dir:        dir,
				Stdin:      entry.Stdin,
				Timeout:    time.Duration(entry.TimeoutMs) * time.Millisecond,
				Env:        entry.Env,
				ReplaceEnv: entry.ReplaceEnv,
			},
			ProjectRoot:   entry.Project,
			Label:         entry.Label,
			JobName:       entry.JobName,
			Params:        entry.Params,
			Cwd:           entry.Cwd,
			PolicyHash:    entry.PolicyHash,
			SealedSHA256:  entry.SealedSHA256,
			ApprovalID:    entry.ApprovalID,
			OpHash:        entry.OpHash,
			TriggerSource: entry.TriggerSource,
			Timeout:       time.Duration(entry.TimeoutMs) * time.Millisecond,
			IdleTimeout:   time.Duration(entry.IdleTimeoutMs) * time.Millisecond,
			Notify:        entry.Notify,
			NotifySession: entry.NotifySession,
			FixedJobID:    entry.JobID,
		}
		if _, err := m.Start(spec); err != nil {
			m.recordRejectedQueuedJob(entry, "dispatch failed: "+err.Error())
		}
	}
}

func (m *JobManager) recordRejectedQueuedJob(entry QueuedJobEntry, reason string) {
	now := time.Now()
	logPath := filepath.Join(m.stateDir(), entry.JobID+".log")
	_ = os.MkdirAll(m.stateDir(), 0o700)
	_ = os.WriteFile(logPath, []byte(reason+"\n"), 0o600)
	code := -1
	doneCh := make(chan struct{})
	close(doneCh)
	job := &managedJob{
		id:            entry.JobID,
		label:         entry.Label,
		jobName:       entry.JobName,
		params:        copyStringMap(entry.Params),
		cwd:           entry.Cwd,
		policyHash:    entry.PolicyHash,
		sealedSHA256:  entry.SealedSHA256,
		approvalID:    entry.ApprovalID,
		opHash:        entry.OpHash,
		triggerSource: entry.TriggerSource,
		projectRoot:   entry.Project,
		status:        "failed",
		exitCode:      &code,
		startedAt:     now,
		finishedAt:    now,
		logPath:       logPath,
		logBytes:      int64(len(reason) + 1),
		notify:        entry.Notify,
		notifySession: entry.NotifySession,
		notifyStatus:  "pending",
		notifyError:   reason,
		doneCh:        doneCh,
	}
	if !entry.Notify {
		job.notifyStatus = "disabled"
	}
	m.mu.Lock()
	m.jobs[entry.JobID] = job
	m.mu.Unlock()
	m.save()
	if entry.Notify {
		evt := m.enqueueOutboxForJob(job)
		m.wg.Add(1)
		go m.deliverOutboxEvent(job, evt)
	}
}

func (m *JobManager) enqueueOutboxForJob(job *managedJob) OutboxEvent {
	snap := job.snapshot()
	tail := readJobTail(snap.LogPath, 4096)
	evt := OutboxEvent{
		JobID:      snap.JobID,
		JobName:    snap.JobName,
		Label:      snap.Label,
		Status:     snap.Status,
		ExitCode:   snap.ExitCode,
		DurationMs: snap.DurationMs,
		LogPath:    snap.LogPath,
		StartedAt:  snap.StartedAt,
		FinishedAt: snap.FinishedAt,
		TriggerContext: TriggerContext{
			Source:        snap.TriggerSource,
			Project:       snap.Project,
			NotifySession: snap.NotifySession,
			ApprovalID:    snap.ApprovalID,
			PolicyHash:    snap.PolicyHash,
			SealedSHA256:  snap.SealedSHA256,
			Params:        copyStringMap(snap.Params),
		},
		DeliveryState: OutboxStatePending,
	}
	evt.Message = formatOutboxEventMessage(evt, tail)
	stored := m.outboxStore().Enqueue(evt)
	if stored.Message == "" {
		evt.EventID = stored.EventID
		evt.Message = formatOutboxEventMessage(evt, tail)
		stored.Message = evt.Message
	}
	return stored
}

// deliverOutboxEvent delivers an OutboxEvent via notifyFn / SendFireAndForgetIn
// with bounded backoff. Unlike legacy 20m TTL expiry, outbox events remain
// durable in outbox.json until delivered and acked.
func (m *JobManager) deliverOutboxEvent(job *managedJob, evt OutboxEvent) {
	defer m.wg.Done()
	select {
	case <-m.stopCh:
		return
	default:
	}
	store := m.outboxStore()
	notify := m.notifyFn
	if notify == nil {
		notify = m.defaultNotify
	}
	tail := readJobTail(evt.LogPath, 4096)
	text := formatOutboxEventMessage(evt, tail)

	attempt := 0
	for {
		select {
		case <-m.stopCh:
			return
		default:
		}
		if !store.MarkSending(evt.EventID) {
			return // already acked
		}
		err := notify(evt.TriggerContext.Project, evt.TriggerContext.NotifySession, text)
		select {
		case <-m.stopCh:
			if err != nil {
				store.MarkFailed(evt.EventID, err.Error())
			}
			return
		default:
		}
		if err == nil {
			store.MarkSent(evt.EventID)
			if job != nil {
				job.mu.Lock()
				job.notifyStatus = "sent"
				job.notifyError = ""
				job.mu.Unlock()
				m.save()
			}
			Audit("job.outbox_sent "+evt.EventID+" "+evt.JobID+" "+evt.Status, nil)
			return
		}
		store.MarkFailed(evt.EventID, err.Error())
		if job != nil {
			job.mu.Lock()
			job.notifyStatus = "failed"
			job.notifyError = err.Error()
			job.mu.Unlock()
			m.save()
		}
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

func (m *JobManager) ListOutbox() []OutboxEvent {
	m.ensureLoaded()
	return m.outboxStore().List()
}

func (m *JobManager) AckOutboxEvent(eventID string) (OutboxEvent, bool) {
	m.ensureLoaded()
	ev, ok := m.outboxStore().Ack(eventID)
	if !ok {
		return OutboxEvent{}, false
	}
	m.mu.Lock()
	if j, exists := m.jobs[ev.JobID]; exists {
		j.mu.Lock()
		j.notifyStatus = "acked"
		j.notifyError = ""
		j.mu.Unlock()
	}
	m.pruneLocked(time.Now())
	m.mu.Unlock()
	m.save()
	RecordApprovalAudit(ApprovalAuditRecord{
		Event:   "outbox_ack",
		Summary: fmt.Sprintf("acked %s (job=%s)", ev.EventID, ev.JobID),
	})
	return ev, true
}

func (m *JobManager) RetryOutboxEvent(eventID string) (OutboxEvent, bool) {
	m.ensureLoaded()
	ev, ok := m.outboxStore().ResetForRetry(eventID)
	if !ok {
		return OutboxEvent{}, false
	}
	if ev.DeliveryState == OutboxStateAcked {
		return ev, true
	}
	m.mu.Lock()
	job := m.jobs[ev.JobID]
	m.mu.Unlock()
	m.wg.Add(1)
	go m.deliverOutboxEvent(job, ev)
	return ev, true
}

// ResumeOutboxAndQueue restarts pending/failed outbox deliveries and drains
// any persisted FIFO queue entries after a daemon restart.
func (m *JobManager) ResumeOutboxAndQueue() {
	m.ensureLoaded()
	pending := m.outboxStore().PendingForRetry()
	for _, ev := range pending {
		m.mu.Lock()
		job := m.jobs[ev.JobID]
		m.mu.Unlock()
		m.wg.Add(1)
		go m.deliverOutboxEvent(job, ev)
	}
	m.drainQueue()
}
