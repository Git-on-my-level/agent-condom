package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestMineOffline(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("ACDM_HOME", home)
	t.Setenv("ACDM_URL", "not-a-node")
	dir := filepath.Join(home, "local data")
	path := filepath.Join(dir, "acdm.sqlite")
	node := fmt.Sprintf("name = 'test'\ndata_dir = %q\n", dir)
	if err := os.WriteFile(filepath.Join(home, "node.toml"), []byte(node), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	clock := types.NewFakeClock(now)
	s, err := store.Open(ctx, store.Options{DataDir: dir, Node: "test", Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i, project := range []string{"older", "demo", "another"} {
		clock.Set(now.AddDate(0, 0, []int{-40, -8, -1}[i]))
		env := types.Envelope{Project: project, IdempotencyKey: "key", Question: "private question", Asker: &types.Asker{ID: "worker"}, Subject: &types.Subject{Key: "example"}}
		in, err := s.CreateOrGetEscalation(ctx, env, "live")
		if err != nil {
			t.Fatal(err)
		}
		id := in.Escalation.ID
		clock.Advance(2 * time.Second)
		j := types.Judged{Outcome: types.OutcomeEscalate, Guard: "guard", JudgeError: "error\ntext\x1b", PrecedentsCited: []string{"rule-1"}}
		if err := s.SaveJudgment(ctx, id, j); err != nil {
			t.Fatal(err)
		}
		if _, err := s.BeginDelivery(ctx, types.Delivery{DeliveryID: "delivery-" + project, EscalationID: id, Channel: "desk"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CloseEscalation(ctx, id, types.ClosedInfo{State: types.ClosedWithdrawn}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.OpenAlert(ctx, types.AlertRecord{ID: "alert", Condition: store.AlertBreaker}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args        []string
		days, total int
		project     string
	}{
		{[]string{"mine"}, 30, 2, ""},
		{[]string{"mine", "--db", path, "--json", "--days", "0"}, 0, 3, ""},
		{[]string{"--json", "mine", "--days=5"}, 5, 1, ""},
		{[]string{"mine", "--project", "demo", "--db", path}, 30, 1, "demo"},
		{[]string{"mine", "--days", "7", "--project", "demo"}, 7, 0, "demo"},
	} {
		deps := cli.Deps{}
		if slices.Contains(tc.args, "--db") {
			deps.NodePath = filepath.Join(home, "missing.toml")
		}
		code, out, stderr := run(t, tc.args, "", deps)
		var r store.MineReport
		if err := json.Unmarshal([]byte(out), &r); err != nil || code != 0 || stderr != "" || strings.Count(out, "\n") != 1 {
			t.Fatalf("%v: %d %q %q, %v", tc.args, code, out, stderr, err)
		}
		if r.WindowDays != tc.days || r.TotalEscalations != tc.total || r.Project != tc.project || len(r.StuckWithdrawals) != tc.total ||
			r.EscalationFunnel.Withdrawn != tc.total || len(r.OpenAlerts) != 1 || strings.Contains(out, "private question") {
			t.Errorf("%v: %+v", tc.args, r)
		}
	}
	code, out, stderr := run(t, []string{"mine", "--text", "--project", "demo"}, "", cli.Deps{})
	if code != 0 || stderr != "" || strings.ContainsAny(out, "\x1b\t") || strings.Contains(out, "delivery-another") {
		t.Fatalf("text: %d %q %q", code, out, stderr)
	}
	for _, want := range []string{"Asks: 1", "project=demo", "Escalation funnel", "Weekly intake", "Judge latency", "p50=2.00", "Human wait",
		"Top askers", "worker", "Top subjects", "example", "Top guards", "Top judge errors", "error text", "Top precedents", "rule-1",
		"Delivery health", "Stuck withdrawals: 1", "delivery-demo", "Open alerts (node-wide): 1", "breaker"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestMineUsage(t *testing.T) {
	for _, args := range [][]string{
		{"mine", "--days", "-1"}, {"mine", "--days=week"}, {"mine", "--days"}, {"mine", "--project"}, {"mine", "--project="},
		{"mine", "--db"}, {"mine", "--db="}, {"mine", "--url", "http://localhost"}, {"mine", "extra"},
		{"mine", "--project", "--text"}, {"mine", "--db", "--json"},
		{"mine", "--text", "--json"}, {"--json", "mine", "--text"}, {"mine", "--output=table"},
	} {
		code, out, stderr := run(t, args, "", cli.Deps{})
		line := parseError(t, args, out, stderr)
		if code != 2 || line.Code != "usage" || line.Next != "acdm help mine" {
			t.Errorf("%v: %d %+v", args, code, line)
		}
	}
	for _, args := range [][]string{{"mine", "--help"}, {"help", "mine"}} {
		code, out, stderr := run(t, args, "", cli.Deps{})
		if code != 0 || stderr != "" || !strings.Contains(out, "Usage: acdm mine") || !strings.Contains(out, "--db PATH") {
			t.Errorf("%v: %d %q %q", args, code, out, stderr)
		}
	}
	missing := filepath.Join(t.TempDir(), "absent.sqlite")
	for _, args := range [][]string{{"mine"}, {"mine", "--db", missing}} {
		code, out, stderr := run(t, args, "", cli.Deps{NodePath: missing})
		if code != 1 || out != "" || !json.Valid([]byte(stderr)) {
			t.Errorf("%v: %d %q %q", args, code, out, stderr)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("created missing database: %v", err)
	}
}
