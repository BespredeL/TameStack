package agents

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"tamestack/internal/ai/memory"
	"tamestack/internal/ai/workflows"
)

type agentEntry struct {
	agent      Agent
	enabled    bool
	interval   time.Duration
	lastRunAt  *time.Time
	nextRunAt  *time.Time
	lastStatus string
	lastError  string
	findings   []AgentFinding
	stopChan   chan struct{}
	running    bool
	runCancel  context.CancelFunc
}

// Supervisor manages life cycle, scheduling, and findings aggregation for autonomous agents.
type Supervisor struct {
	mu            sync.RWMutex
	agents        map[string]*agentEntry
	memoryService *memory.Service
	allFindings   []AgentFinding
	maxFindings   int
	isRunning     bool
	isStopping    bool
	isStopped     bool
	stopDone      chan struct{}
	rootCtx       context.Context
	rootCancel    context.CancelFunc
	wg            sync.WaitGroup
	activeRuns    map[string]context.CancelFunc
}

// NewSupervisor instantiates the agent supervisor.
func NewSupervisor(memService *memory.Service) *Supervisor {
	return &Supervisor{
		agents:        make(map[string]*agentEntry),
		activeRuns:    make(map[string]context.CancelFunc),
		memoryService: memService,
		allFindings:   make([]AgentFinding, 0),
		maxFindings:   100,
	}
}

// Register adds an autonomous agent to the supervisor pool.
func (s *Supervisor) Register(agent Agent) {
	if agent == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	id := agent.ID()
	if cancel := s.activeRuns[id]; cancel != nil {
		cancel()
	}
	if previous := s.agents[id]; previous != nil {
		if previous.stopChan != nil {
			close(previous.stopChan)
			previous.stopChan = nil
		}
		if previous.runCancel != nil {
			previous.runCancel()
		}
	}
	entry := &agentEntry{
		agent:      agent,
		enabled:    true,
		interval:   agent.DefaultInterval(),
		lastStatus: "idle",
		findings:   make([]AgentFinding, 0),
	}
	s.agents[id] = entry
	if s.isRunning && !s.isStopping {
		s.startAgentLoopLocked(id, entry)
	}
}

// Start launches scheduling loops for all enabled agents.
func (s *Supervisor) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.isRunning || s.isStopping {
		return
	}
	s.isStopped = false
	s.isRunning = true
	s.rootCtx, s.rootCancel = context.WithCancel(ctx)
	for id, entry := range s.agents {
		if entry.enabled {
			s.startAgentLoopLocked(id, entry)
		}
	}
}

// Stop cancels scheduled and manual runs and waits until all agent work has exited.
func (s *Supervisor) Stop() {
	s.mu.Lock()
	if s.isStopping {
		done := s.stopDone
		s.mu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	s.isStopping = true
	s.isStopped = true
	s.isRunning = false
	s.stopDone = make(chan struct{})
	done := s.stopDone
	if s.rootCancel != nil {
		s.rootCancel()
	}
	for _, cancel := range s.activeRuns {
		cancel()
	}
	for _, entry := range s.agents {
		if entry.stopChan != nil {
			close(entry.stopChan)
			entry.stopChan = nil
		}
		if entry.runCancel != nil {
			entry.runCancel()
		}
	}
	s.mu.Unlock()

	// TriggerAgent and scheduler registration both add to wg under mu and reject
	// work after isStopping becomes true, so the WaitGroup cannot gain new work here.
	s.wg.Wait()

	s.mu.Lock()
	s.rootCtx = nil
	s.rootCancel = nil
	s.isStopping = false
	s.stopDone = nil
	close(done)
	s.mu.Unlock()
}

func (s *Supervisor) startAgentLoopLocked(id string, entry *agentEntry) {
	if entry.stopChan != nil {
		close(entry.stopChan)
	}
	stopCh := make(chan struct{})
	entry.stopChan = stopCh
	interval := entry.interval
	if interval < 10*time.Second {
		interval = 10 * time.Second
	}
	next := time.Now().Add(interval)
	entry.nextRunAt = &next
	rootCtx := s.rootCtx

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-rootCtx.Done():
				return
			case <-stopCh:
				return
			case <-ticker.C:
				_, _ = s.TriggerAgent(rootCtx, id)
				s.mu.Lock()
				if s.isRunning && s.agents[id] == entry && entry.enabled {
					nxt := time.Now().Add(interval)
					entry.nextRunAt = &nxt
				}
				s.mu.Unlock()
			}
		}
	}()
}

// runScheduledAgent delegates panic handling and lifecycle tracking to TriggerAgent.
func (s *Supervisor) runScheduledAgent(agentID string) {
	s.mu.RLock()
	ctx := s.rootCtx
	s.mu.RUnlock()
	if ctx == nil {
		return
	}
	_, _ = s.TriggerAgent(ctx, agentID)
}

// TriggerAgent executes a single agent run immediately on demand.
func (s *Supervisor) TriggerAgent(ctx context.Context, agentID string) ([]AgentFinding, error) {
	s.mu.Lock()
	if s.isStopping || s.isStopped {
		s.mu.Unlock()
		return nil, fmt.Errorf("supervisor is stopped or stopping")
	}
	entry, exists := s.agents[agentID]
	if !exists {
		s.mu.Unlock()
		return nil, fmt.Errorf("агент %s не найден", agentID)
	}
	if entry.running || s.activeRuns[agentID] != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("агент %s уже выполняется", agentID)
	}

	runCtx, cancel := context.WithCancel(ctx)
	entry.running = true
	entry.runCancel = cancel
	s.activeRuns[agentID] = cancel
	now := time.Now().UTC()
	entry.lastRunAt = &now
	entry.lastStatus = "running"
	entry.lastError = ""
	s.wg.Add(1)
	s.mu.Unlock()

	defer s.wg.Done()
	defer cancel()

	findings, runErr := runAgentSafely(runCtx, agentID, entry.agent)

	s.mu.Lock()
	if s.agents[agentID] != entry {
		entry.running = false
		entry.runCancel = nil
		delete(s.activeRuns, agentID)
		s.mu.Unlock()
		return nil, fmt.Errorf("agent %s was replaced during run", agentID)
	}
	if runErr != nil {
		entry.running = false
		entry.runCancel = nil
		entry.lastStatus = "error"
		entry.lastError = runErr.Error()
		delete(s.activeRuns, agentID)
		s.mu.Unlock()
		return nil, runErr
	}

	entry.lastError = ""
	hasWarning := false
	for _, finding := range findings {
		if finding.Severity == workflows.SeverityCritical || finding.Severity == workflows.SeverityWarning {
			hasWarning = true
			break
		}
	}
	if hasWarning {
		entry.lastStatus = "warning"
	} else {
		entry.lastStatus = "healthy"
	}
	entry.findings = append([]AgentFinding(nil), findings...)
	for _, finding := range findings {
		s.allFindings = append(s.allFindings, finding)
		if len(s.allFindings) > s.maxFindings {
			s.allFindings = s.allFindings[len(s.allFindings)-s.maxFindings:]
		}
	}
	memoryService := s.memoryService
	s.mu.Unlock()

	// Do not hold the supervisor lock while persistence performs I/O. The run remains
	// in the WaitGroup, so Stop still waits for critical findings to be persisted.
	if memoryService != nil {
		for _, finding := range findings {
			if finding.Severity == workflows.SeverityCritical {
				serverID := finding.ServerID
				_, _ = memoryService.SaveFact(runCtx, &serverID, "anomaly", finding.Title, finding.Details, "agent:"+finding.AgentID)
			}
		}
	}
	s.mu.Lock()
	entry.running = false
	entry.runCancel = nil
	delete(s.activeRuns, agentID)
	s.mu.Unlock()
	return findings, nil
}

func runAgentSafely(ctx context.Context, agentID string, agent Agent) (findings []AgentFinding, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("agent panicked",
				slog.String("agent_id", agentID),
				slog.Any("panic", recovered),
				slog.String("stack", string(debug.Stack())))
			err = fmt.Errorf("agent %s panicked: %v", agentID, recovered)
			findings = nil
		}
	}()
	return agent.Run(ctx)
}

// ToggleAgent enables or disables automatic runs for an agent.
func (s *Supervisor) ToggleAgent(agentID string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry, exists := s.agents[agentID]
	if !exists {
		return fmt.Errorf("агент %s не найден", agentID)
	}
	if entry.enabled == enabled {
		return nil
	}

	entry.enabled = enabled
	if enabled && s.isRunning && !s.isStopping {
		s.startAgentLoopLocked(agentID, entry)
	} else if !enabled {
		if entry.stopChan != nil {
			close(entry.stopChan)
			entry.stopChan = nil
		}
		if entry.running && entry.runCancel != nil {
			entry.runCancel()
		}
		entry.nextRunAt = nil
		if !entry.running {
			entry.lastStatus = "idle"
		}
	}
	return nil
}

// GetStatuses returns current observability state for all registered agents.
func (s *Supervisor) GetStatuses() []AgentStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()

	statuses := make([]AgentStatus, 0, len(s.agents))
	for _, entry := range s.agents {
		status := AgentStatus{
			ID:              entry.agent.ID(),
			Name:            entry.agent.Name(),
			Description:     entry.agent.Description(),
			Enabled:         entry.enabled,
			IntervalSeconds: int(entry.interval.Seconds()),
			LastRunAt:       entry.lastRunAt,
			NextRunAt:       entry.nextRunAt,
			LastStatus:      entry.lastStatus,
			LastError:       entry.lastError,
			FindingsCount:   len(entry.findings),
			RecentFindings:  append([]AgentFinding(nil), entry.findings...),
		}
		statuses = append(statuses, status)
	}
	return statuses
}

// GetFindings returns global chronological list of findings.
func (s *Supervisor) GetFindings(limit int) []AgentFinding {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if limit <= 0 || limit > len(s.allFindings) {
		limit = len(s.allFindings)
	}
	result := make([]AgentFinding, limit)
	copy(result, s.allFindings[len(s.allFindings)-limit:])
	return result
}
