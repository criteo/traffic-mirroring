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

	in := make(chan mirror.Request)
	mod.SetInput(in)
	go func() {
		for range mod.Output() {
		}
	}()

	const keys = 20
	for i := 0; i < keys; i++ {
		in <- mirror.Request{Path: fmt.Sprintf("/%d", i)}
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
