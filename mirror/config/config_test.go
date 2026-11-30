package config_test

import (
	"strings"
	"testing"

	"github.com/criteo/traffic-mirroring/mirror/config"
	_ "github.com/criteo/traffic-mirroring/mirror/modules/control"
	"github.com/stretchr/testify/require"
)

func TestCreate(t *testing.T) {
	cfg, err := config.Create(strings.NewReader(`{
		"listen_addr": "127.0.0.1:0",
		"pipeline": [{"type": "control.identity", "config": {}}]
	}`))
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1:0", cfg.ListenAddr)
	require.Equal(t, "control.identity.0", cfg.Pipeline.Children()[0][0].Context().Name)

	cfg, err = config.Create(strings.NewReader(`
		[{"type": "control.identity", "config": {}}]`))
	require.NoError(t, err)
	require.Empty(t, cfg.ListenAddr)
	require.Len(t, cfg.Pipeline.Children()[0], 1)
}

func TestCreateErrors(t *testing.T) {
	for _, in := range []string{
		`{}`,
		`{"listen_addr": "127.0.0.1:0"}`,
		`[{"type": "control.nope", "config": {}}]`,
		`{"pipeline": [`,
	} {
		_, err := config.Create(strings.NewReader(in))
		require.Error(t, err, in)
	}
}
