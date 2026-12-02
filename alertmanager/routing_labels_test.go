package main

import (
	"errors"
	"reflect"
	"testing"

	"github.com/b-harvest/Harvestmon/repository"
	"github.com/prometheus/common/model"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

// stubAgentLookup replaces findAgentByInstance for the test and returns a
// pointer to the number of lookups made.
func stubAgentLookup(t *testing.T, agent *repository.Agent, err error) *int {
	t.Helper()
	calls := 0
	orig := findAgentByInstance
	findAgentByInstance = func(string) (*repository.Agent, error) {
		calls++
		return agent, err
	}
	t.Cleanup(func() { findAgentByInstance = orig })
	return &calls
}

// testAlertManager returns an AlertManager with a logger whose entries can be
// inspected, and installs it as the global used by the Slack path.
func testAlertManager(t *testing.T) (*AlertManager, *logtest.Hook) {
	t.Helper()
	logger, hook := logtest.NewNullLogger()
	logger.SetLevel(log.DebugLevel)
	am := NewAlertManager(log.NewEntry(logger))
	orig := alertManager
	alertManager = am
	t.Cleanup(func() { alertManager = orig })
	return am, hook
}

func assertNoErrorLogs(t *testing.T, hook *logtest.Hook) {
	t.Helper()
	for _, e := range hook.AllEntries() {
		if e.Level <= log.ErrorLevel {
			t.Errorf("unexpected %s log (would fire ErrorHook): %s", e.Level, e.Message)
		}
	}
}

func monadAgent() *repository.Agent {
	return &repository.Agent{
		Instance: "Test_monad_TV_IDC",
		Labels: []repository.Label{
			{Key: "chain", Value: "monad"},
			{Key: "network", Value: "testnet"},
			{Key: "team", Value: "infra"},
		},
	}
}

// absent(metric{instance="..."}) keeps only the instance label, so the alert
// arrives without chain/network (the 11/30 catch-all page).
func absentAlert() *AlertMessage {
	return &AlertMessage{
		Instance:   "Test_monad_TV_IDC",
		AlertEvent: "eth:stuck",
		AlertLevel: "critical",
		Summary:    "block height stuck",
		Status:     model.AlertFiring,
		Labels:     map[string]string{"instance": "Test_monad_TV_IDC"},
	}
}

func TestFillRoutingLabels_FillsFromAgentAndRoutesPD(t *testing.T) {
	am, hook := testAlertManager(t)
	calls := stubAgentLookup(t, monadAgent(), nil)
	sent := capturePDEvents(t)

	msg := absentAlert()
	am.fillRoutingLabels(msg)

	if *calls != 1 {
		t.Fatalf("agent lookups = %d, want 1", *calls)
	}
	if _, err := testPDConfig().notify(msg); err != nil {
		t.Fatal(err)
	}
	details := (*sent)[0].Payload.Details.(map[string]string)
	if details["chain"] != "monad" || details["network"] != "testnet" {
		t.Fatalf("Payload.Details = %v, want chain=monad network=testnet", details)
	}
	if _, ok := msg.Labels["team"]; ok {
		t.Errorf("only chain/network should be filled, got labels %v", msg.Labels)
	}
	assertNoErrorLogs(t, hook)
}

func TestFillRoutingLabels_ExistingChainSkipsLookup(t *testing.T) {
	am, _ := testAlertManager(t)
	calls := stubAgentLookup(t, monadAgent(), nil)

	msg := absentAlert()
	msg.Labels["chain"] = "ethereum"
	am.fillRoutingLabels(msg)

	if *calls != 0 {
		t.Fatalf("agent lookups = %d, want 0 when chain is present", *calls)
	}
	want := map[string]string{"instance": "Test_monad_TV_IDC", "chain": "ethereum"}
	if !reflect.DeepEqual(msg.Labels, want) {
		t.Fatalf("labels = %v, want %v", msg.Labels, want)
	}
}

func TestFillRoutingLabels_DoesNotOverwriteNetwork(t *testing.T) {
	am, _ := testAlertManager(t)
	stubAgentLookup(t, monadAgent(), nil)

	msg := absentAlert()
	msg.Labels["network"] = "mainnet"
	am.fillRoutingLabels(msg)

	if msg.Labels["chain"] != "monad" || msg.Labels["network"] != "mainnet" {
		t.Fatalf("labels = %v, want chain=monad filled and network=mainnet kept", msg.Labels)
	}
}

func TestFillRoutingLabels_LookupFailureSendsWithoutChain(t *testing.T) {
	am, hook := testAlertManager(t)
	stubAgentLookup(t, nil, errors.New("agent not found"))
	sent := capturePDEvents(t)

	msg := absentAlert()
	am.fillRoutingLabels(msg)
	if _, err := testPDConfig().notify(msg); err != nil {
		t.Fatal(err)
	}

	if len(*sent) != 1 {
		t.Fatalf("sent %d events, want 1 (alert must not be dropped)", len(*sent))
	}
	if _, ok := (*sent)[0].Payload.Details.(map[string]string)["chain"]; ok {
		t.Fatalf("Payload.Details = %v, want no chain", (*sent)[0].Payload.Details)
	}
	if hook.LastEntry() == nil || hook.LastEntry().Level != log.WarnLevel {
		t.Errorf("want a warning log for the failed lookup, got %v", hook.LastEntry())
	}
	assertNoErrorLogs(t, hook)
}

func TestFillRoutingLabels_AgentWithoutChainWarnsOnly(t *testing.T) {
	am, hook := testAlertManager(t)
	stubAgentLookup(t, &repository.Agent{Instance: "Test_monad_TV_IDC"}, nil)

	msg := absentAlert()
	am.fillRoutingLabels(msg)

	if _, ok := msg.Labels["chain"]; ok {
		t.Fatalf("labels = %v, want no chain", msg.Labels)
	}
	assertNoErrorLogs(t, hook)
}

func TestFillRoutingLabels_NilLabels(t *testing.T) {
	am, _ := testAlertManager(t)
	stubAgentLookup(t, monadAgent(), nil)

	msg := absentAlert()
	msg.Labels = nil
	am.fillRoutingLabels(msg)

	if msg.Labels["chain"] != "monad" {
		t.Fatalf("labels = %v, want chain=monad", msg.Labels)
	}
}

func TestFillRoutingLabels_InternalInstanceSkipsLookup(t *testing.T) {
	am, hook := testAlertManager(t)
	calls := stubAgentLookup(t, nil, errors.New("agent not found"))

	msg := &AlertMessage{Instance: internalInstance, AlertEvent: "alertmanager:error"}
	am.fillRoutingLabels(msg)

	if *calls != 0 {
		t.Fatalf("agent lookups = %d, want 0 for %s", *calls, internalInstance)
	}
	assertNoErrorLogs(t, hook)
}

// Slack Ack/Start on an ErrorHook message used to log "agent not found" at
// Error, which fires ErrorHook again.
func TestPDRoutingLabels_InternalInstanceSkipsLookup(t *testing.T) {
	_, hook := testAlertManager(t)
	calls := stubAgentLookup(t, nil, errors.New("agent not found"))

	if got := pdRoutingLabels(string(internalInstance)); got != nil {
		t.Fatalf("pdRoutingLabels() = %v, want nil", got)
	}
	if *calls != 0 {
		t.Fatalf("agent lookups = %d, want 0", *calls)
	}
	assertNoErrorLogs(t, hook)
}

func TestPDRoutingLabels_FromAgent(t *testing.T) {
	testAlertManager(t)
	stubAgentLookup(t, monadAgent(), nil)

	want := map[string]string{"chain": "monad", "network": "testnet"}
	if got := pdRoutingLabels("Test_monad_TV_IDC"); !reflect.DeepEqual(got, want) {
		t.Fatalf("pdRoutingLabels() = %v, want %v", got, want)
	}
}
