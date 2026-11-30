package control

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/criteo/traffic-mirroring/mirror/graph"
	"github.com/stretchr/testify/require"
)

func TestSplitByReusesModuleNames(t *testing.T) {
	ctx := &mirror.ModuleContext{Type: SplitByName, Name: "split", Names: mirror.NewNamer()}
	mod, err := NewSplitBy(ctx, []byte(`{
		"expr": "{req.path}",
		"pipeline": {"type": "control.identity", "config": {}}
	}`))
	require.NoError(t, err)

	in := make(chan *mirror.Request)
	mod.SetInput(in)
	go func() {
		for range mod.Output() {
		}
	}()

	const keys = 20
	for i := 0; i < keys; i++ {
		in <- &mirror.Request{Path: fmt.Sprintf("/%d", i)}
	}

	require.Eventually(t, func() bool { return len(mod.Children()) == keys }, time.Second, time.Millisecond)
	children := mod.Children()
	for _, c := range children {
		require.Equal(t, "control.identity.0", c[1].Context().Name)
	}

	// The graph still draws one node per pipeline.
	dot := graph.FromModule(mod).String()
	require.Equal(t, keys, strings.Count(dot, "control.identity.0<BR />"))
}

func TestSplitByShutdownFlushesPipelines(t *testing.T) {
	mod, err := NewSplitBy(&mirror.ModuleContext{}, []byte(`{
		"expr": "{req.path}",
		"pipeline": {"type": "control.seq", "config": [
			{"type": "control.decouple", "config": {"quiet": true, "queue_size": 1000}},
			{"type": "control.identity", "config": {}}
		]}
	}`))
	require.NoError(t, err)

	const total = 200
	in := make(chan *mirror.Request, total)
	for i := 0; i < total; i++ {
		in <- &mirror.Request{Path: fmt.Sprintf("/%d", i%10)}
	}
	close(in)
	mod.SetInput(in)

	n := 0
	for range mod.Output() {
		n++
	}
	require.Equal(t, total, n)
}

func TestSplitByReapsInactivePipelines(t *testing.T) {
	mod, err := NewSplitBy(&mirror.ModuleContext{}, []byte(`{
		"expr": "{req.path}",
		"pipeline": {"type": "control.identity", "config": {}}
	}`))
	require.NoError(t, err)
	s := mod.(*SplitBy)
	s.reapEvery = 5 * time.Millisecond
	s.inactiveAfter = 10 * time.Millisecond

	in := make(chan *mirror.Request)
	mod.SetInput(in)
	go func() {
		for range mod.Output() {
		}
	}()

	hasPipelineFor := func(v string) func() bool {
		return func() bool {
			c := mod.Children()
			return len(c) == 1 && c[0][0].Context().Name == v
		}
	}

	in <- &mirror.Request{Path: "/a"}
	require.Eventually(t, hasPipelineFor("/a"), time.Second, time.Millisecond)

	require.Eventually(t, hasPipelineFor("Awaiting data"), time.Second, time.Millisecond)

	// A new request for the same value gets a new pipeline.
	in <- &mirror.Request{Path: "/a"}
	require.Eventually(t, hasPipelineFor("/a"), time.Second, time.Millisecond)
	close(in)
}
