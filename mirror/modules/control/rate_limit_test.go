package control

import (
	"testing"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/stretchr/testify/require"
)

func runRateLimit(t *testing.T, cfg string, reqs []*mirror.Request) (int, time.Duration) {
	mod, err := NewRateLimit(&mirror.ModuleContext{}, []byte(cfg))
	require.NoError(t, err)

	in := make(chan *mirror.Request, len(reqs))
	for _, r := range reqs {
		in <- r
	}
	close(in)

	start := time.Now()
	mod.SetInput(in)
	n := 0
	for range mod.Output() {
		n++
	}
	return n, time.Since(start)
}

func emptyRequests(n int) []*mirror.Request {
	res := make([]*mirror.Request, n)
	for i := range res {
		res[i] = &mirror.Request{}
	}
	return res
}

func TestRateLimitStatic(t *testing.T) {
	n, d := runRateLimit(t, `{"rps": 100}`, emptyRequests(11))
	require.Equal(t, 11, n)
	require.GreaterOrEqual(t, d, 100*time.Millisecond)
}

func TestRateLimitDynamic(t *testing.T) {
	withRPS := func(rps int64) *mirror.Request {
		return &mirror.Request{Meta: map[string]*mirror.MetaValue{
			"rps": {Value: &mirror.MetaValue_Int{Int: rps}},
		}}
	}

	// The first request asks for 1000 rps, the next ones for 20: the limit
	// follows the request instead of staying at 1000.
	reqs := []*mirror.Request{withRPS(1000), withRPS(20), withRPS(20), withRPS(20)}
	n, d := runRateLimit(t, `{"rps": "{req.meta.rps.int}"}`, reqs)
	require.Equal(t, 4, n)
	require.GreaterOrEqual(t, d, 100*time.Millisecond)

	// A non-positive value drops the request.
	n, _ = runRateLimit(t, `{"rps": "{req.meta.rps.int}"}`, []*mirror.Request{withRPS(0), withRPS(1000)})
	require.Equal(t, 1, n)
}

func TestRateLimitConfigErrors(t *testing.T) {
	for _, cfg := range []string{`{}`, `{"rps": 0}`, `{"rps": -1}`} {
		_, err := NewRateLimit(&mirror.ModuleContext{}, []byte(cfg))
		require.Error(t, err, cfg)
	}
}
