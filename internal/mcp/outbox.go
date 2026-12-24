package mcp

// Durable local Outbox support for Jobs completion notifications:
//   - outbox.json stores terminal result envelopes with CSPRNG event_id.
//   - Delivery runs automatically over existing GatewaySender.SendFireAndForgetIn
//     with bounded backoff within notifyTTL across daemon restarts.
//   - Jobs are NOT pinned against pruning by outbox state.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	OutboxFileName = "outbox.json"
	OutboxVersion  = 1

	OutboxStatePending = "pending"
	OutboxStateSending = "sending"
	OutboxStateSent    = "sent"
	OutboxStateAcked   = "acked"
	OutboxStateFailed  = "failed"
	OutboxStateExpired = "expired"
)

// TriggerContext captures who/what started a job for audit and cloud context.
type TriggerContext struct {
	Source        string            `json:"source,omitempty"` // mcp | tui | auto_detach | queued
	Project       string            `json:"project,omitempty"`
	NotifySession string            `json:"notify_session,omitempty"`
	ApprovalID    string            `json:"approval_id,omitempty"`
	PolicyHash    string            `json:"policy_hash,omitempty"`
	SealedSHA256  string            `json:"sealed_sha256,omitempty"`
	Params        map[string]string `json:"params,omitempty"`
}

// OutboxEvent is the durable terminal result envelope stored in outbox.json.
type OutboxEvent struct {
	EventID        string         `json:"event_id"`
	JobID          string         `json:"job_id"`
	JobName        string         `json:"job_name,omitempty"`
	Label          string         `json:"label,omitempty"`
	Status         string         `json:"status"`
	ExitCode       *int           `json:"exit_code,omitempty"`
	DurationMs     int64          `json:"duration_ms,omitempty"`
	LogPath        string         `json:"log_path"`
	StartedAt      string         `json:"started_at"`
	FinishedAt     string         `json:"finished_at"`
	CreatedAt      string         `json:"created_at"`
	TriggerContext TriggerContext `json:"trigger_context"`
	DeliveryState  string         `json:"delivery_state"` // pending | sending | sent | acked | failed
	Attempts       int            `json:"attempts"`
	LastAttemptAt  string         `json:"last_attempt_at,omitempty"`
	SentAt         string         `json:"sent_at,omitempty"`
	AckedAt        string         `json:"acked_at,omitempty"`
	LastError      string         `json:"last_error,omitempty"`
	Message        string         `json:"message,omitempty"`
}

type PersistedOutboxStore struct {
	Version int           `json:"version"`
	Events  []OutboxEvent `json:"events"`
}

type OutboxStore struct {
	mu     sync.Mutex
	dir    string
	events map[string]*OutboxEvent
	byJob  map[string][]string
}

func NewOutboxStore(dir string) *OutboxStore {
	s := &OutboxStore{
		dir:    dir,
		events: map[string]*OutboxEvent{},
		byJob:  map[string][]string{},
	}
	if dir != "" {
		s.loadLocked()
	}
	return s
}

func generateEventID() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("evt-%x", time.Now().UnixNano())
	}
	return "evt-" + hex.EncodeToString(buf)
}

func (s *OutboxStore) loadLocked() {
	if s.dir == "" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, OutboxFileName))
	if err != nil {
		return
	}
	var store PersistedOutboxStore
	if json.Unmarshal(raw, &store) != nil {
		return
	}
	s.events = map[string]*OutboxEvent{}
	s.byJob = map[string][]string{}
	for i := range store.Events {
		ev := store.Events[i]
		if ev.EventID == "" {
			continue
		}
		if ev.DeliveryState == OutboxStateSending {
			// Reset in-flight sends after restart for at-least-once delivery.
			ev.DeliveryState = OutboxStatePending
		}
		cp := ev
		s.events[cp.EventID] = &cp
		s.byJob[cp.JobID] = append(s.byJob[cp.JobID], cp.EventID)
	}
}

func (s *OutboxStore) saveLocked() error {
	if s.dir == "" {
		return nil
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	items := make([]OutboxEvent, 0, len(s.events))
	for _, ev := range s.events {
		items = append(items, *ev)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt > items[j].CreatedAt })
	data, err := json.MarshalIndent(PersistedOutboxStore{
		Version: OutboxVersion,
		Events:  items,
	}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.dir, OutboxFileName), data, 0o600)
}

func (s *OutboxStore) SetDir(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir != dir {
		s.dir = dir
		s.loadLocked()
	}
}

// Enqueue creates or returns the existing terminal OutboxEvent for a job.
// Idempotent per job_id + status so restarts never duplicate terminal envelopes.
func (s *OutboxStore) Enqueue(evt OutboxEvent) OutboxEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.byJob[evt.JobID] {
		if existing, ok := s.events[id]; ok && existing.Status == evt.Status {
			return *existing
		}
	}
	if evt.EventID == "" {
		evt.EventID = generateEventID()
	}
	if evt.CreatedAt == "" {
		evt.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if evt.DeliveryState == "" {
		evt.DeliveryState = OutboxStatePending
	}
	cp := evt
	s.events[cp.EventID] = &cp
	s.byJob[cp.JobID] = append(s.byJob[cp.JobID], cp.EventID)
	_ = s.saveLocked()
	return cp
}

func (s *OutboxStore) Get(eventID string) (OutboxEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev, ok := s.events[eventID]
	if !ok {
		return OutboxEvent{}, false
	}
	return *ev, true
}

func (s *OutboxStore) List() []OutboxEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]OutboxEvent, 0, len(s.events))
	for _, ev := range s.events {
		out = append(out, *ev)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

func (s *OutboxStore) MarkSending(eventID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev, ok := s.events[eventID]
	if !ok || ev.DeliveryState == OutboxStateAcked || ev.DeliveryState == OutboxStateSent || ev.DeliveryState == OutboxStateExpired {
		return false
	}
	ev.DeliveryState = OutboxStateSending
	ev.Attempts++
	ev.LastAttemptAt = time.Now().UTC().Format(time.RFC3339)
	_ = s.saveLocked()
	return true
}

func (s *OutboxStore) MarkSent(eventID string) (OutboxEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev, ok := s.events[eventID]
	if !ok {
		return OutboxEvent{}, false
	}
	if ev.DeliveryState != OutboxStateAcked {
		ev.DeliveryState = OutboxStateSent
	}
	ev.SentAt = time.Now().UTC().Format(time.RFC3339)
	ev.LastError = ""
	_ = s.saveLocked()
	return *ev, true
}

func (s *OutboxStore) MarkFailed(eventID, errMsg string) (OutboxEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev, ok := s.events[eventID]
	if !ok {
		return OutboxEvent{}, false
	}
	if ev.DeliveryState != OutboxStateAcked {
		ev.DeliveryState = OutboxStateFailed
	}
	ev.LastError = errMsg
	_ = s.saveLocked()
	return *ev, true
}

func (s *OutboxStore) MarkExpired(eventID, errMsg string) (OutboxEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev, ok := s.events[eventID]
	if !ok {
		return OutboxEvent{}, false
	}
	if ev.DeliveryState != OutboxStateAcked && ev.DeliveryState != OutboxStateSent {
		ev.DeliveryState = OutboxStateExpired
	}
	ev.LastError = errMsg
	_ = s.saveLocked()
	return *ev, true
}

func (s *OutboxStore) Ack(eventID string) (OutboxEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev, ok := s.events[eventID]
	if !ok {
		return OutboxEvent{}, false
	}
	ev.DeliveryState = OutboxStateAcked
	ev.AckedAt = time.Now().UTC().Format(time.RFC3339)
	ev.LastError = ""
	_ = s.saveLocked()
	return *ev, true
}

func (s *OutboxStore) ResetForRetry(eventID string) (OutboxEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev, ok := s.events[eventID]
	if !ok {
		return OutboxEvent{}, false
	}
	if ev.DeliveryState == OutboxStateAcked {
		return *ev, true
	}
	ev.DeliveryState = OutboxStatePending
	ev.LastError = ""
	_ = s.saveLocked()
	return *ev, true
}

func (s *OutboxStore) PendingForRetry() []OutboxEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []OutboxEvent
	for _, ev := range s.events {
		if ev.DeliveryState == OutboxStatePending || ev.DeliveryState == OutboxStateFailed {
			out = append(out, *ev)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
	return out
}

func formatOutboxEventMessage(evt OutboxEvent, tail string) string {
	exitStr := "-"
	if evt.ExitCode != nil {
		exitStr = fmt.Sprintf("%d", *evt.ExitCode)
	}
	dur := (time.Duration(evt.DurationMs) * time.Millisecond).Round(100 * time.Millisecond)
	proj := filepath.Base(evt.TriggerContext.Project)
	if proj == "" || proj == "." {
		proj = evt.TriggerContext.Project
	}
	parts := []string{
		"[MUSE-JOB-EVENT]",
		"event_id=" + evt.EventID,
		"job=" + evt.JobID,
		"status=" + evt.Status,
		"exit=" + exitStr,
		"duration=" + dur.String(),
		"project=" + proj,
	}
	if evt.JobName != "" {
		parts = append(parts, "template="+evt.JobName)
	}
	if evt.Label != "" {
		parts = append(parts, "label="+strings.Join(strings.Fields(evt.Label), "_"))
	}
	if evt.TriggerContext.Source != "" {
		parts = append(parts, "trigger="+evt.TriggerContext.Source)
	}
	if evt.TriggerContext.SealedSHA256 != "" {
		s := evt.TriggerContext.SealedSHA256
		if len(s) > 12 {
			s = s[:12]
		}
		parts = append(parts, "sealed_sha256="+s)
	}
	if evt.StartedAt != "" {
		parts = append(parts, "started="+evt.StartedAt)
	}
	if evt.FinishedAt != "" {
		parts = append(parts, "finished="+evt.FinishedAt)
	}
	parts = append(parts, "log="+evt.LogPath)
	msg := strings.Join(parts, " ")
	if compact := compactTailPreview(tail); compact != "" {
		msg += " | tail: " + compact
	}
	return msg
}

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

func outboxEventRefTime(evt OutboxEvent) time.Time {
	if evt.FinishedAt != "" {
		if t, err := time.Parse(time.RFC3339, evt.FinishedAt); err == nil {
			return t
		}
	}
	if evt.CreatedAt != "" {
		if t, err := time.Parse(time.RFC3339, evt.CreatedAt); err == nil {
			return t
		}
	}
	return time.Now()
}

// deliverOutboxEvent automatically delivers an OutboxEvent via notifyFn /
// SendFireAndForgetIn with bounded backoff until deadline elapses.
func (m *JobManager) deliverOutboxEvent(job *managedJob, evt OutboxEvent, deadline time.Time) {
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

	if deadline.IsZero() {
		deadline = outboxEventRefTime(evt).Add(m.notifyTTL)
	}
	attempt := 0
	for {
		select {
		case <-m.stopCh:
			return
		default:
		}
		if time.Now().After(deadline) {
			store.MarkExpired(evt.EventID, "expired before delivery")
			if job != nil {
				job.mu.Lock()
				if job.notifyStatus != "sent" {
					job.notifyStatus = "expired"
					job.notifyError = "expired before delivery"
				}
				job.mu.Unlock()
				m.save()
			}
			Audit("job.outbox_expired "+evt.EventID+" "+evt.JobID+" "+evt.Status, nil)
			return
		}
		if !store.MarkSending(evt.EventID) {
			return // already sent, acked, or expired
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
		if time.Now().After(deadline) {
			store.MarkExpired(evt.EventID, err.Error())
			if job != nil {
				job.mu.Lock()
				job.notifyStatus = "expired"
				job.notifyError = err.Error()
				job.mu.Unlock()
				m.save()
			}
			Audit("job.outbox_expired "+evt.EventID+" "+evt.JobID+" "+evt.Status, err)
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

// ResumeOutbox retries pending/failed outbox deliveries within notifyTTL after
// a daemon restart, expiring any past-TTL entries.
func (m *JobManager) ResumeOutbox() {
	m.ensureLoaded()
	now := time.Now()
	store := m.outboxStore()
	pending := store.PendingForRetry()
	expiredAny := false
	for _, ev := range pending {
		m.mu.Lock()
		job := m.jobs[ev.JobID]
		m.mu.Unlock()
		if now.Sub(outboxEventRefTime(ev)) > m.notifyTTL {
			store.MarkExpired(ev.EventID, "expired across daemon restart")
			if job != nil {
				job.mu.Lock()
				if job.notifyStatus == "pending" || job.notifyStatus == "failed" {
					job.notifyStatus = "expired"
					job.notifyError = "expired across daemon restart"
					expiredAny = true
				}
				job.mu.Unlock()
			}
			continue
		}
		m.wg.Add(1)
		go m.deliverOutboxEvent(job, ev, outboxEventRefTime(ev).Add(m.notifyTTL))
	}
	if expiredAny {
		m.save()
	}
}
