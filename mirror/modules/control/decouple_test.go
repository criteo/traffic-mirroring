package control

import (
	"testing"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

func TestDecoupleConfig(t *testing.T) {
	mod, err := NewDecouple(&mirror.ModuleContext{}, []byte(`{"quiet": true, "queue_size": 3}`))
	require.NoError(t, err)
	require.True(t, mod.(*Decouple).quiet)
	require.Equal(t, 3, cap(mod.(*Decouple).out))

	mod, err = NewDecouple(&mirror.ModuleContext{}, []byte(`{}`))
	require.NoError(t, err)
	require.False(t, mod.(*Decouple).quiet)
	require.Equal(t, 100, cap(mod.(*Decouple).out))
}

func TestDecoupleDrops(t *testing.T) {
	mod, err := NewDecouple(&mirror.ModuleContext{Name: "decouple-test"}, []byte(`{"quiet": true, "queue_size": 2}`))
	require.NoError(t, err)

	in := make(chan *mirror.Request)
	mod.SetInput(in)
	for i := 0; i < 5; i++ {
		in <- &mirror.Request{}
	}
	close(in)

	// Nothing reads the output yet: 2 requests fit in the queue, 3 are dropped.
	require.Eventually(t, func() bool {
		return testutil.ToFloat64(droppedTotal.WithLabelValues("decouple-test")) == 3
	}, time.Second, time.Millisecond)

	n := 0
	for range mod.Output() {
		n++
	}
	require.Equal(t, 2, n)
}
