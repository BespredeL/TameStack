package agents

import (
	"context"
	"testing"
	"time"

	"tamestack/internal/ai/workflows"
)

type mockAgent struct {
	id       string
	name     string
	interval time.Duration
	runCount int
	findings []AgentFinding
}

func (m *mockAgent) ID() string                     { return m.id }
func (m *mockAgent) Name() string                   { return m.name }
func (m *mockAgent) Description() string            { return "Mock test agent" }
func (m *mockAgent) DefaultInterval() time.Duration { return m.interval }
func (m *mockAgent) Run(ctx context.Context) ([]AgentFinding, error) {
	m.runCount++
	return m.findings, nil
}

func TestSupervisorLifecycleAndTrigger(t *testing.T) {
	sup := NewSupervisor(nil)

	agent1 := &mockAgent{
		id:       "agent_test_1",
		name:     "Test Agent 1",
		interval: 1 * time.Hour,
		findings: []AgentFinding{
			{
				ID:        "f-1",
				AgentID:   "agent_test_1",
				ServerID:  "srv-1",
				Severity:  workflows.SeverityCritical,
				Title:     "Test Critical Anomaly",
				Details:   "Detailed test anomaly description",
				CreatedAt: time.Now().UTC(),
			},
		},
	}

	sup.Register(agent1)

	statuses := sup.GetStatuses()
	if len(statuses) != 1 {
		t.Fatalf("expected 1 agent status, got %d", len(statuses))
	}
	if statuses[0].ID != "agent_test_1" {
		t.Fatalf("expected agent_test_1, got %s", statuses[0].ID)
	}
	if !statuses[0].Enabled {
		t.Fatalf("expected agent to be enabled by default")
	}

	// Manual trigger
	ctx := context.Background()
	findings, err := sup.TriggerAgent(ctx, "agent_test_1")
	if err != nil {
		t.Fatalf("TriggerAgent returned error: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected 1 finding, got %d", len(findings))
	}
	if agent1.runCount != 1 {
		t.Fatalf("expected runCount=1, got %d", agent1.runCount)
	}

	allFindings := sup.GetFindings(10)
	if len(allFindings) != 1 {
		t.Fatalf("expected 1 global finding, got %d", len(allFindings))
	}

	// Toggle agent
	err = sup.ToggleAgent("agent_test_1", false)
	if err != nil {
		t.Fatalf("failed to toggle agent: %v", err)
	}

	statuses = sup.GetStatuses()
	if statuses[0].Enabled {
		t.Fatalf("expected agent to be disabled")
	}

	// Start / Stop supervisor.
	sup.Start(ctx)
	time.Sleep(50 * time.Millisecond)
	sup.Stop()
}

type blockingAgent struct {
	id      string
	started chan struct{}
	release chan struct{}
}

func (a *blockingAgent) ID() string                     { return a.id }
func (a *blockingAgent) Name() string                   { return a.id }
func (a *blockingAgent) Description() string            { return "Blocking test agent" }
func (a *blockingAgent) DefaultInterval() time.Duration { return time.Hour }
func (a *blockingAgent) Run(ctx context.Context) ([]AgentFinding, error) {
	close(a.started)
	<-a.release // deliberately ignores cancellation to verify that Stop really waits
	return nil, nil
}

func TestSupervisorStopWaitsForActiveManualRun(t *testing.T) {
	sup := NewSupervisor(nil)
	agent := &blockingAgent{id: "blocking", started: make(chan struct{}), release: make(chan struct{})}
	sup.Register(agent)

	runDone := make(chan error, 1)
	go func() {
		_, err := sup.TriggerAgent(context.Background(), agent.id)
		runDone <- err
	}()
	<-agent.started

	stopDone := make(chan struct{})
	go func() {
		sup.Stop()
		close(stopDone)
	}()
	select {
	case <-stopDone:
		t.Fatal("Stop returned before active agent run exited")
	case <-time.After(30 * time.Millisecond):
	}

	close(agent.release)
	select {
	case <-stopDone:
	case <-time.After(time.Second):
		t.Fatal("Stop did not return after active agent run exited")
	}
	if err := <-runDone; err != nil {
		t.Fatalf("TriggerAgent returned error: %v", err)
	}
}

func TestSupervisorRejectsConcurrentRunForSameAgent(t *testing.T) {
	sup := NewSupervisor(nil)
	agent := &blockingAgent{id: "single-flight", started: make(chan struct{}), release: make(chan struct{})}
	sup.Register(agent)

	firstDone := make(chan error, 1)
	go func() {
		_, err := sup.TriggerAgent(context.Background(), agent.id)
		firstDone <- err
	}()
	<-agent.started
	if _, err := sup.TriggerAgent(context.Background(), agent.id); err == nil {
		t.Fatal("expected second concurrent run to be rejected")
	}
	close(agent.release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first run returned error: %v", err)
	}
}

func TestSupervisorRecordsPanicAsError(t *testing.T) {
	sup := NewSupervisor(nil)
	agent := &panicAgent{id: "panic-agent"}
	sup.Register(agent)
	if _, err := sup.TriggerAgent(context.Background(), agent.id); err == nil {
		t.Fatal("expected panic to be converted to an error")
	}
	statuses := sup.GetStatuses()
	if len(statuses) != 1 || statuses[0].LastStatus != "error" {
		t.Fatalf("expected error status after panic, got %#v", statuses)
	}
}

type panicAgent struct { id string }
func (a *panicAgent) ID() string { return a.id }
func (a *panicAgent) Name() string { return a.id }
func (a *panicAgent) Description() string { return "Panicking test agent" }
func (a *panicAgent) DefaultInterval() time.Duration { return time.Hour }
func (a *panicAgent) Run(context.Context) ([]AgentFinding, error) { panic("test panic") }

func TestSupervisorStopWaitsForManualRunBeforeStart(t *testing.T) {
	sup := NewSupervisor(nil)
	agent := &blockingAgent{id: "manual-before-start", started: make(chan struct{}), release: make(chan struct{})}
	sup.Register(agent)
	runDone := make(chan error, 1)
	go func() {
		_, err := sup.TriggerAgent(context.Background(), agent.id)
		runDone <- err
	}()
	<-agent.started

	stopDone := make(chan struct{})
	go func() {
		sup.Stop()
		close(stopDone)
	}()
	select {
	case <-stopDone:
		t.Fatal("Stop returned while a manual run was still active")
	case <-time.After(30 * time.Millisecond):
	}
	close(agent.release)
	select {
	case <-stopDone:
	case <-time.After(time.Second):
		t.Fatal("Stop did not wait for the manual run to finish")
	}
	if err := <-runDone; err != nil {
		t.Fatalf("TriggerAgent returned error: %v", err)
	}
}

func TestConcurrentStopCallersWaitForSameShutdown(t *testing.T) {
	sup := NewSupervisor(nil)
	agent := &blockingAgent{id: "concurrent-stop", started: make(chan struct{}), release: make(chan struct{})}
	sup.Register(agent)
	go func() { _, _ = sup.TriggerAgent(context.Background(), agent.id) }()
	<-agent.started

	firstDone := make(chan struct{})
	secondDone := make(chan struct{})
	go func() { sup.Stop(); close(firstDone) }()
	go func() { sup.Stop(); close(secondDone) }()
	select {
	case <-secondDone:
		t.Fatal("concurrent Stop returned before the active run completed")
	case <-time.After(30 * time.Millisecond):
	}
	close(agent.release)
	select {
	case <-firstDone:
	case <-time.After(time.Second):
		t.Fatal("first Stop did not finish")
	}
	select {
	case <-secondDone:
	case <-time.After(time.Second):
		t.Fatal("second Stop did not wait for shutdown completion")
	}
}

func TestSupervisorRegisterReplacementDoesNotOverlapActiveRun(t *testing.T) {
	sup := NewSupervisor(nil)
	oldAgent := &blockingAgent{
		id: "replace-active",
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	sup.Register(oldAgent)

	oldDone := make(chan error, 1)
	go func() {
		_, err := sup.TriggerAgent(context.Background(), oldAgent.id)
		oldDone <- err
	}()
	<-oldAgent.started

	replacement := &mockAgent{id: oldAgent.id, interval: time.Hour}
	sup.Register(replacement)

	if _, err := sup.TriggerAgent(context.Background(), replacement.id); err == nil {
		t.Fatal("replacement agent must not overlap the previous active run")
	}
	if replacement.runCount != 0 {
		t.Fatalf("replacement agent ran while previous instance was active: %d", replacement.runCount)
	}

	close(oldAgent.release)
	if err := <-oldDone; err == nil {
		t.Fatal("expected previous run result to be discarded after replacement")
	}

	if _, err := sup.TriggerAgent(context.Background(), replacement.id); err != nil {
		t.Fatalf("replacement agent should run after previous instance exits: %v", err)
	}
	if replacement.runCount != 1 {
		t.Fatalf("expected replacement runCount=1, got %d", replacement.runCount)
	}
}

func TestSupervisorDiscardsLateFindingsFromReplacedAgent(t *testing.T) {
	sup := NewSupervisor(nil)
	oldAgent := &lateFindingAgent{
		id: "late-replacement",
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	sup.Register(oldAgent)

	oldDone := make(chan error, 1)
	go func() {
		_, err := sup.TriggerAgent(context.Background(), oldAgent.id)
		oldDone <- err
	}()
	<-oldAgent.started

	sup.Register(&mockAgent{id: oldAgent.id, interval: time.Hour})
	close(oldAgent.release)
	if err := <-oldDone; err == nil {
		t.Fatal("expected replaced agent result to be discarded")
	}
	if got := sup.GetFindings(10); len(got) != 0 {
		t.Fatalf("stale findings from replaced agent were published: %#v", got)
	}
}

type lateFindingAgent struct {
	id      string
	started chan struct{}
	release chan struct{}
}

func (a *lateFindingAgent) ID() string                     { return a.id }
func (a *lateFindingAgent) Name() string                   { return a.id }
func (a *lateFindingAgent) Description() string            { return "Late result test agent" }
func (a *lateFindingAgent) DefaultInterval() time.Duration { return time.Hour }
func (a *lateFindingAgent) Run(context.Context) ([]AgentFinding, error) {
	close(a.started)
	<-a.release
	return []AgentFinding{{ID: "stale-finding", AgentID: a.id, Title: "stale"}}, nil
}

func TestSupervisorStopCancelsRunAfterAgentReplacement(t *testing.T) {
	sup := NewSupervisor(nil)
	started := make(chan struct{})
	cancelled := make(chan struct{})
	agent := &contextAwareAgent{id: "cancel-replaced", started: started, cancelled: cancelled}
	sup.Register(agent)

	runDone := make(chan error, 1)
	go func() {
		_, err := sup.TriggerAgent(context.Background(), agent.id)
		runDone <- err
	}()
	<-started

	sup.Register(&mockAgent{id: agent.id, interval: time.Hour})
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("replacing an agent did not cancel its active run")
	}

	stopDone := make(chan struct{})
	go func() {
		sup.Stop()
		close(stopDone)
	}()
	select {
	case <-stopDone:
	case <-time.After(time.Second):
		t.Fatal("Stop did not wait for replaced agent run to exit")
	}
	if err := <-runDone; err == nil {
		t.Fatal("expected cancelled agent run to return a cancellation error")
	}
}

type contextAwareAgent struct {
	id        string
	started   chan struct{}
	cancelled chan struct{}
}

func (a *contextAwareAgent) ID() string                     { return a.id }
func (a *contextAwareAgent) Name() string                   { return a.id }
func (a *contextAwareAgent) Description() string            { return "Context-aware test agent" }
func (a *contextAwareAgent) DefaultInterval() time.Duration { return time.Hour }
func (a *contextAwareAgent) Run(ctx context.Context) ([]AgentFinding, error) {
	close(a.started)
	<-ctx.Done()
	close(a.cancelled)
	return nil, ctx.Err()
}

func TestSupervisorRegisterWhileRunningStartsScheduler(t *testing.T) {
	sup := NewSupervisor(nil)
	sup.Start(context.Background())

	agent := &mockAgent{id: "registered-after-start", interval: time.Hour}
	sup.Register(agent)

	sup.mu.RLock()
	entry := sup.agents[agent.id]
	loopStarted := entry != nil && entry.stopChan != nil
	sup.mu.RUnlock()
	if !loopStarted {
		t.Fatal("agent registered after Start must receive a scheduler loop")
	}
	sup.Stop()
}

func TestSupervisorCanRestartAfterStop(t *testing.T) {
	sup := NewSupervisor(nil)
	sup.Register(&mockAgent{id: "restartable", interval: time.Hour})

	sup.Start(context.Background())
	sup.Stop()

	sup.Start(context.Background())
	sup.mu.RLock()
	running := sup.isRunning
	entry := sup.agents["restartable"]
	loopStarted := entry != nil && entry.stopChan != nil
	sup.mu.RUnlock()

	if !running || !loopStarted {
		t.Fatal("supervisor did not restart its scheduler after Stop")
	}
	sup.Stop()
}

func TestSupervisorRejectsTriggerAfterStop(t *testing.T) {
	sup := NewSupervisor(nil)
	sup.Register(&mockAgent{id: "stopped-agent", interval: time.Hour})
	sup.Stop()
	if _, err := sup.TriggerAgent(context.Background(), "stopped-agent"); err == nil {
		t.Fatal("expected trigger to be rejected after Stop")
	}
}
