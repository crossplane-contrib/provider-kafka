package main

import (
	"testing"

	"github.com/alecthomas/kong"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFlagsValidate(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		args    []string
		wantErr string
	}{
		"Defaults":                {},
		"ZeroReconcileRate":       {args: []string{"--max-reconcile-rate=0"}, wantErr: "--max-reconcile-rate must be positive"},
		"NegativeConcurrency":     {args: []string{"--max-concurrent-reconciles=-1"}, wantErr: "--max-concurrent-reconciles must be positive"},
		"ZeroClientIdleTimeout":   {args: []string{"--client-idle-timeout=0s"}, wantErr: "--client-idle-timeout must be positive"},
		"ZeroConnectionTimeout":   {args: []string{"--broker-connection-timeout=0s"}, wantErr: "--broker-connection-timeout must be positive"},
		"IndependentRateAndLimit": {args: []string{"--max-reconcile-rate=5", "--max-concurrent-reconciles=20"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var f flags
			p, err := kong.New(&f)
			require.NoError(t, err)

			_, err = p.Parse(tc.args)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Positive(t, f.MaxReconcileRate)
			assert.Positive(t, f.MaxConcurrentReconciles)
		})
	}
}
