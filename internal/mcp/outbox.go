package mcp

// Durable local Outbox & persisted FIFO Queue support for Closed Jobs / Jobs.
//   - outbox.json stores terminal result envelopes with CSPRNG event_id.
//   - Finished jobs with unacked outbox entries are immune to pruneLocked.
//   - Delivery runs over existing GatewaySender.SendFireAndForgetIn with
//     exponential backoff; ack transitions sent -> acked (local API today,
//     plugs into cloud dedupe/ack endpoint when available).
//   - queue.json persists FIFO waiting jobs when max_concurrent_jobs is full.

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

	QueueFileName = "queue.json"
	QueueVersion  = 1

	OutboxStatePending = "pending"
	OutboxStateSending = "sending"
	OutboxStateSent    = "sent"
	OutboxStateAcked   = "acked"
	OutboxStateFailed  = "failed"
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

// QueuedJobEntry represents a job waiting in the persisted FIFO daemon queue.
type QueuedJobEntry struct {
	JobID         string            `json:"job_id"`
	Label         string            `json:"label,omitempty"`
	JobName       string            `json:"job_name,omitempty"`
	Argv          []string          `json:"argv,omitempty"`
	Command       string            `json:"command,omitempty"`
	Shell         string            `json:"shell,omitempty"`
	Stdin         string            `json:"stdin,omitempty"`
	Cwd           string            `json:"cwd,omitempty"`
	Env           []string          `json:"env,omitempty"`
	ReplaceEnv    bool              `json:"replace_env,omitempty"`
	Params        map[string]string `json:"params,omitempty"`
	Project       string            `json:"project"`
	PolicyHash    string            `json:"policy_hash,omitempty"`
	SealedSHA256  string            `json:"sealed_sha256,omitempty"`
	ApprovalID    string            `json:"approval_id,omitempty"`
	OpHash        string            `json:"op_hash,omitempty"`
	TriggerSource string            `json:"trigger_source,omitempty"`
	TimeoutMs     int64             `json:"timeout_ms,omitempty"`
	IdleTimeoutMs int64             `json:"idle_timeout_ms,omitempty"`
	Notify        bool              `json:"notify"`
	NotifySession string            `json:"notify_session,omitempty"`
	QueuedAt      string            `json:"queued_at"`
}

type PersistedQueueStore struct {
	Version int              `json:"version"`
	Items   []QueuedJobEntry `json:"items"`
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

func (s *OutboxStore) HasUnackedForJob(jobID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, eid := range s.byJob[jobID] {
		if ev, ok := s.events[eid]; ok && ev.DeliveryState != OutboxStateAcked {
			return true
		}
	}
	return false
}

func (s *OutboxStore) MarkSending(eventID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev, ok := s.events[eventID]
	if !ok || ev.DeliveryState == OutboxStateAcked {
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

func loadQueueFromDisk(dir string) []QueuedJobEntry {
	raw, err := os.ReadFile(filepath.Join(dir, QueueFileName))
	if err != nil {
		return nil
	}
	var store PersistedQueueStore
	if json.Unmarshal(raw, &store) != nil {
		return nil
	}
	return store.Items
}

func saveQueueToDisk(dir string, items []QueuedJobEntry) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if items == nil {
		items = []QueuedJobEntry{}
	}
	data, err := json.MarshalIndent(PersistedQueueStore{
		Version: QueueVersion,
		Items:   items,
	}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, QueueFileName), data, 0o600)
}
