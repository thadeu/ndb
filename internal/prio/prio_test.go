package prio

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// oneCPU runs a test as on a server of one CPU, with a short budget and
// pause.
func oneCPU(t *testing.T) {
	t.Helper()

	procs.Store(1)

	oldBudget, oldPause := Budget, MaxPause
	Budget, MaxPause = 2048, 200*time.Millisecond

	t.Cleanup(func() {
		procs.Store(0)

		Budget, MaxPause = oldBudget, oldPause
	})
}

// overBudget reads a task to its budget, so its next step demotes it.
func overBudget(ctx context.Context) {
	_ = Step(ctx, int(Budget))
}

func TestStepWithoutATaskOnlyChecksTheContext(t *testing.T) {
	oneCPU(t)

	if err := Step(context.Background(), 1024); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := Step(ctx, 1024); err == nil {
		t.Fatal("a canceled context did not stop the step")
	}
}

func TestAShortTaskIsNeverDemoted(t *testing.T) {
	oneCPU(t)

	Budget = 1 << 40

	var demoted atomic.Int64

	ctx, end := Start(context.Background(), func(context.Context) error {
		demoted.Add(1)

		return nil
	})

	for range 1000 {
		if err := Step(ctx, 1024); err != nil {
			t.Fatal(err)
		}
	}

	end()

	if demoted.Load() != 0 || Foreground() != 0 {
		t.Fatalf("demoted %d, foreground %d", demoted.Load(), Foreground())
	}
}

func TestATaskOverItsBudgetIsDemotedOnce(t *testing.T) {
	oneCPU(t)

	var demoted atomic.Int64

	ctx, end := Start(context.Background(), func(context.Context) error {
		demoted.Add(1)

		return nil
	})

	if Foreground() != 1 {
		t.Fatalf("foreground %d, want 1", Foreground())
	}

	var wg sync.WaitGroup

	for range 64 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			_ = Step(ctx, 1024)
		}()
	}

	wg.Wait()

	if demoted.Load() != 1 || Foreground() != 0 {
		t.Fatalf("demoted %d times, foreground %d", demoted.Load(), Foreground())
	}

	end()

	if Foreground() != 0 {
		t.Fatalf("the end of a demoted task changed the foreground: %d", Foreground())
	}
}

func TestADemotedTaskWaitsForTheForeground(t *testing.T) {
	oneCPU(t)

	bg, endBg := Start(context.Background(), nil)
	defer endBg()

	overBudget(bg)

	if err := Step(bg, 1024); err != nil {
		t.Fatal(err)
	}

	_, endFg := Start(context.Background(), nil)
	done := make(chan time.Duration)

	go func() {
		start := time.Now()
		_ = Step(bg, 1024)

		done <- time.Since(start)
	}()

	select {
	case took := <-done:
		t.Fatalf("the background step did not wait for the foreground (%v)", took)
	case <-time.After(30 * time.Millisecond):
	}

	endFg()

	select {
	case took := <-done:
		if took > 150*time.Millisecond {
			t.Fatalf("the step waited %v after the foreground ended", took)
		}
	case <-time.After(time.Second):
		t.Fatal("the background step did not go on when the foreground ended")
	}
}

func TestAPauseHasALimit(t *testing.T) {
	oneCPU(t)

	MaxPause = 20 * time.Millisecond

	bg, endBg := Start(context.Background(), nil)
	defer endBg()

	overBudget(bg)

	_ = Step(bg, 1024)

	_, endFg := Start(context.Background(), nil)
	defer endFg()

	start := time.Now()

	if err := Step(bg, 1024); err != nil {
		t.Fatal(err)
	}

	if took := time.Since(start); took < 15*time.Millisecond || took > 500*time.Millisecond {
		t.Fatalf("paused %v, want about MaxPause", took)
	}
}

func TestAPauseEndsWithTheContext(t *testing.T) {
	oneCPU(t)

	MaxPause = time.Minute

	ctx, cancel := context.WithCancel(context.Background())
	bg, endBg := Start(ctx, nil)

	defer endBg()

	overBudget(bg)

	_ = Step(bg, 1024)

	_, endFg := Start(context.Background(), nil)
	defer endFg()

	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	if err := Step(bg, 1024); err == nil {
		t.Fatal("a canceled pause gave no error")
	}
}

func TestOnManyCPUsTheBackgroundGoesOnBesideOneForegroundTask(t *testing.T) {
	oneCPU(t)

	procs.Store(4)

	MaxPause = time.Minute

	bg, endBg := Start(context.Background(), nil)
	defer endBg()

	overBudget(bg)

	_ = Step(bg, 1024)

	_, endFg := Start(context.Background(), nil)
	defer endFg()

	done := make(chan struct{})

	go func() {
		_ = Step(bg, 1024)

		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("with 4 CPUs and one foreground task the background waited")
	}
}

func TestADemotionErrorStopsTheTask(t *testing.T) {
	oneCPU(t)

	ctx, end := Start(context.Background(), func(context.Context) error { return context.Canceled })
	defer end()

	overBudget(ctx)

	if err := Step(ctx, 1024); err == nil {
		t.Fatal("the error of the demotion was lost")
	}
}
