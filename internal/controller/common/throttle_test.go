package common

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// fixedDelay is a limiter whose every token is available after d.
type fixedDelay struct{ d time.Duration }

func (f fixedDelay) When(string) time.Duration { return f.d }
func (fixedDelay) Forget(string)               {}
func (fixedDelay) NumRequeues(string) int      { return 0 }

func TestThrottle(t *testing.T) {
	t.Parallel()

	errBoom := errors.New("boom")
	req := reconcile.Request{}
	req.Name = "topic"

	t.Run("PassesResultAndErrorThrough", func(t *testing.T) {
		t.Parallel()

		want := reconcile.Result{RequeueAfter: time.Minute}
		r := Throttle(reconcile.Func(func(context.Context, reconcile.Request) (reconcile.Result, error) {
			return want, errBoom
		}), fixedDelay{})

		got, err := r.Reconcile(t.Context(), req)
		require.ErrorIs(t, err, errBoom)
		assert.Equal(t, want, got)
	})

	t.Run("WaitsForTokenBeforeReconciling", func(t *testing.T) {
		t.Parallel()

		const delay = 50 * time.Millisecond
		start := time.Now()
		var calledAfter time.Duration
		r := Throttle(reconcile.Func(func(context.Context, reconcile.Request) (reconcile.Result, error) {
			calledAfter = time.Since(start)
			return reconcile.Result{}, nil
		}), fixedDelay{d: delay})

		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, calledAfter, delay)
	})

	t.Run("StopsWaitingWhenContextIsDone", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		called := false
		r := Throttle(reconcile.Func(func(context.Context, reconcile.Request) (reconcile.Result, error) {
			called = true
			return reconcile.Result{}, nil
		}), fixedDelay{d: time.Hour})

		_, err := r.Reconcile(ctx, req)
		require.ErrorIs(t, err, context.Canceled)
		assert.False(t, called, "inner reconciler must not run without a token")
	})
}
