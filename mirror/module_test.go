package mirror

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRPS(t *testing.T) {
	c := &ModuleContext{}
	t0 := time.Unix(1000, 0)

	for i := 0; i < 3; i++ {
		c.countRequest(t0)
	}
	require.Equal(t, 0, c.rpsAt(t0))
	require.Equal(t, 3, c.rpsAt(t0.Add(time.Second)))
	require.Equal(t, 0, c.rpsAt(t0.Add(2*time.Second)))

	c.countRequest(t0.Add(time.Second))
	require.Equal(t, 3, c.rpsAt(t0.Add(time.Second)))
	require.Equal(t, 1, c.rpsAt(t0.Add(2*time.Second)))

	c.countRequest(t0.Add(5 * time.Second))
	require.Equal(t, 0, c.rpsAt(t0.Add(5*time.Second)))
}

func TestNamer(t *testing.T) {
	n := NewNamer()
	require.Equal(t, "sink.http.0", n.Name("sink.http"))

	c := n.Clone()
	require.Equal(t, "sink.http.1", n.Name("sink.http"))
	require.Equal(t, "sink.file.0", n.Name("sink.file"))

	require.Equal(t, "sink.http.1", c.Name("sink.http"))
	require.Equal(t, "sink.file.0", c.Name("sink.file"))
}
