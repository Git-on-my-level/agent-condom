package driver

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestRunCommandEmptyArgvAndOrphanCleanup(t *testing.T) {
	if _, err := RunCommand(context.Background(), nil, nil); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("RunCommand(nil) = %v, want ErrPermanent", err)
	}
	if _, err := RunCommand(context.Background(), []string{""}, nil); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("RunCommand([\"\"]) = %v, want ErrPermanent", err)
	}

	// A command whose leader exits while a background child holds stdout open
	// must kill the child process group once WaitDelay expires.
	marker := filepath.Join(t.TempDir(), "orphan-survived")
	script := filepath.Join(t.TempDir(), "orphan.sh")
	body := "#!/bin/sh\n(sleep 2 && touch \"$1\") &\necho ok\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	out, _ := RunCommand(context.Background(), []string{script, marker}, nil)
	if !strings.Contains(string(out), "ok") {
		t.Fatalf("stdout = %q, want ok", out)
	}
	time.Sleep(2200 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("orphaned child survived leader exit: %v", err)
	}
}

func TestReadOnlyDriverTimeoutsAreTransientNotUncertain(t *testing.T) {
	timeoutRunner := func(ctx context.Context, _ []string, _ io.Reader) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	t.Run("exec read-only verbs", func(t *testing.T) {
		d := &ExecDriver{cmd: newCommand([]string{"fake"}, timeoutRunner, 15*time.Millisecond)}
		if _, err := d.OpenCount(context.Background(), types.OpenCountRequest{}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
			t.Fatalf("exec OpenCount timeout = %v, want ErrTransient", err)
		}
		if _, err := d.Find(context.Background(), types.FindRequest{DeliveryID: "d1"}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
			t.Fatalf("exec Find timeout = %v, want ErrTransient", err)
		}
		if _, err := d.Poll(context.Background(), types.PollRequest{Handles: []string{"h1"}}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
			t.Fatalf("exec Poll timeout = %v, want ErrTransient", err)
		}
		if _, err := d.Deliver(context.Background(), types.DeliverRequest{DeliveryID: "d1"}); !errors.Is(err, types.ErrUncertain) {
			t.Fatalf("exec Deliver timeout = %v, want ErrUncertain", err)
		}
	})

	t.Run("anx read-only vs write timeouts", func(t *testing.T) {
		d := NewANXDriver(timeoutRunner, 15*time.Millisecond)
		if _, err := d.OpenCount(context.Background(), types.OpenCountRequest{}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
			t.Fatalf("anx OpenCount timeout = %v, want ErrTransient", err)
		}
		if _, err := d.Find(context.Background(), types.FindRequest{DeliveryID: "d1"}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
			t.Fatalf("anx Find timeout = %v, want ErrTransient", err)
		}
		if _, err := d.Poll(context.Background(), types.PollRequest{Handles: []string{"h1"}}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
			t.Fatalf("anx Poll timeout = %v, want ErrTransient", err)
		}
		if _, err := d.Deliver(context.Background(), types.DeliverRequest{DeliveryID: "d1", Envelope: types.Envelope{Question: "Q?"}}); !errors.Is(err, types.ErrUncertain) {
			t.Fatalf("anx Deliver timeout = %v, want ErrUncertain", err)
		}
		if err := d.Withdraw(context.Background(), types.WithdrawRequest{Handle: "h1", Reason: "done"}); !errors.Is(err, types.ErrUncertain) {
			t.Fatalf("anx Withdraw timeout = %v, want ErrUncertain", err)
		}
	})

	t.Run("t3 read-only vs write timeouts", func(t *testing.T) {
		d := NewT3Driver(timeoutRunner, nil, 15*time.Millisecond)
		if _, err := d.OpenCount(context.Background(), types.OpenCountRequest{}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
			t.Fatalf("t3 OpenCount timeout = %v, want ErrTransient", err)
		}
		if _, err := d.Find(context.Background(), types.FindRequest{DeliveryID: "d1"}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
			t.Fatalf("t3 Find timeout = %v, want ErrTransient", err)
		}
		if _, err := d.Poll(context.Background(), types.PollRequest{Handles: []string{"h1"}}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
			t.Fatalf("t3 Poll timeout = %v, want ErrTransient", err)
		}
		if _, err := d.Deliver(context.Background(), types.DeliverRequest{DeliveryID: "d1", Envelope: types.Envelope{Question: "Q?"}}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
			t.Fatalf("t3 Deliver pre-write list timeout = %v, want ErrTransient", err)
		}
		if err := d.Withdraw(context.Background(), types.WithdrawRequest{Handle: "h1", Reason: "done"}); !errors.Is(err, types.ErrUncertain) {
			t.Fatalf("t3 Withdraw timeout = %v, want ErrUncertain", err)
		}
	})
}

func TestExecFindRejectsMissingAndEmptyHandle(t *testing.T) {
	for _, payload := range []string{`{}`, `null`, `{"handle":""}`} {
		d := &ExecDriver{cmd: newCommand([]string{"fake"}, func(context.Context, []string, io.Reader) ([]byte, error) {
			return []byte(payload), nil
		}, time.Second)}
		if _, err := d.Find(context.Background(), types.FindRequest{DeliveryID: "d1"}); !errors.Is(err, types.ErrTransient) {
			t.Fatalf("Find(%s) = %v, want ErrTransient", payload, err)
		}
	}
}

func TestT3WithdrawSendsWithdrawalMessage(t *testing.T) {
	var gotArgs []string
	var gotStdin string
	d := NewT3Driver(func(_ context.Context, argv []string, stdin io.Reader) ([]byte, error) {
		gotArgs = append([]string{}, argv...)
		body, _ := io.ReadAll(stdin)
		gotStdin = string(body)
		return []byte(`{}`), nil
	}, nil, time.Second)
	if err := d.Withdraw(context.Background(), types.WithdrawRequest{
		Handle:  "thread-42",
		Reason:  "superseded",
		Options: map[string]any{"base_dir": "/tmp/t3"},
	}); err != nil {
		t.Fatal(err)
	}
	want := "t3 thread send --base-dir /tmp/t3 --json -- thread-42 -"
	if strings.Join(gotArgs, " ") != want {
		t.Fatalf("argv = %q, want %q", strings.Join(gotArgs, " "), want)
	}
	if gotStdin != "This decision request was withdrawn. superseded" {
		t.Fatalf("stdin = %q", gotStdin)
	}
}

func TestANXRejectsWhitespacePaddedNullResult(t *testing.T) {
	d := NewANXDriver(func(context.Context, []string, io.Reader) ([]byte, error) {
		return []byte(`{"ok":true,"result": null }`), nil
	}, time.Second)
	if _, err := d.OpenCount(t.Context(), types.OpenCountRequest{}); !errors.Is(err, types.ErrTransient) {
		t.Fatalf("OpenCount(null result) = %v, want ErrTransient", err)
	}
}

func TestT3PollEmptyHandlesSkipsCommandAndMissingBinaryIsPermanent(t *testing.T) {
	calls := 0
	d := NewT3Driver(func(context.Context, []string, io.Reader) ([]byte, error) {
		calls++
		return nil, &exec.Error{Name: "t3", Err: exec.ErrNotFound}
	}, nil, time.Second)

	poll, err := d.Poll(t.Context(), types.PollRequest{})
	if err != nil || len(poll.Results) != 0 || calls != 0 {
		t.Fatalf("Poll(empty) = %+v, err=%v, calls=%d; want empty with 0 calls", poll, err, calls)
	}

	if _, err := d.Deliver(t.Context(), types.DeliverRequest{
		DeliveryID: "d-missing-t3",
		Envelope:   types.Envelope{Question: "Ship?"},
	}); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("Deliver with missing t3 binary = %v, want ErrPermanent", err)
	}
}
