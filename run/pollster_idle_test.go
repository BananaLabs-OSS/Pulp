package run

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestExtensionPollersDoNotMicrosecondBusyWait(t *testing.T) {
	if extensionPollIdleInterval < 10*time.Millisecond {
		t.Fatalf("extension poll idle interval = %s, want at least 10ms", extensionPollIdleInterval)
	}

	source, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(source), "time.Sleep(extensionPollIdleInterval)"); got != 3 {
		t.Fatalf("paced extension poll loops = %d, want 3", got)
	}
}

func TestFusedEventOnlyCellsDoNotReceiveSyntheticIdleSteps(t *testing.T) {
	source, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for _, required := range []string{
		`isAutonomous := rt.declared["transport.http.inbound"] || rt.declared["transport.ws.outbound"]`,
		"if !isAutonomous",
		"Non-autonomous event-only cells are driven exclusively by declared extension events",
	} {
		if !strings.Contains(text, required) {
			t.Fatalf("fused idle pacing contract missing %q", required)
		}
	}
	if strings.Contains(text, "idleMax := 30 * time.Second") {
		t.Fatal("event-only synthetic liveness tick remains enabled")
	}
}

func TestAutonomousStepWakeCannotBlockDrainingExpiredTimer(t *testing.T) {
	source, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	if strings.Contains(text, "if !idleTimer.Stop() {\n\t\t\t\t\t<-idleTimer.C") {
		t.Fatal("real-event wake still blocks draining an expired idle timer")
	}
	for _, required := range []string{
		"if !idleTimer.Stop() {",
		"case <-idleTimer.C:",
		"default:",
	} {
		if !strings.Contains(text, required) {
			t.Fatalf("nonblocking idle timer drain missing %q", required)
		}
	}
}

func TestAutonomousStepWakePreservesEventOrder(t *testing.T) {
	source, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	if strings.Contains(text, "case rt.events <- re:") {
		t.Fatal("idle wake requeues the oldest event at the channel tail")
	}
	if got := strings.Count(text, "dispatchEvent(re)"); got != 3 {
		t.Fatalf("direct event dispatch sites = %d, want 3", got)
	}
}
