package fsutil

import (
	"errors"
	"testing"
	"time"
)

func TestRetryBusy(t *testing.T) {
	errBusy, errOther := errors.New("busy"), errors.New("other")
	busy := func(err error) bool { return errors.Is(err, errBusy) }
	run := func(wait time.Duration, results ...error) (int, error) {
		calls := 0
		err := retryBusy(func() error {
			r := results[min(calls, len(results)-1)]
			calls++
			return r
		}, busy, wait)
		return calls, err
	}

	if calls, err := run(time.Minute, errBusy, errBusy, nil); err != nil || calls != 3 {
		t.Errorf("busy twice, then free: %d calls, err=%v; want 3 calls and no error", calls, err)
	}
	if calls, err := run(time.Minute, errBusy, errOther); !errors.Is(err, errOther) || calls != 2 {
		t.Errorf("busy, then another error: %d calls, err=%v; want 2 calls and the other error", calls, err)
	}
	if calls, err := run(time.Minute, errOther); !errors.Is(err, errOther) || calls != 1 {
		t.Errorf("another error: %d calls, err=%v; want 1 call and that error", calls, err)
	}
	if calls, err := run(20*time.Millisecond, errBusy); !errors.Is(err, errBusy) || calls < 2 {
		t.Errorf("never free: %d calls, err=%v; want a retry and then the busy error", calls, err)
	}
}
