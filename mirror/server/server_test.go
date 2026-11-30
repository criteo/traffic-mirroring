package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/stretchr/testify/require"
)

type leaf struct{ ctx *mirror.ModuleContext }

func (l leaf) Context() *mirror.ModuleContext  { return l.ctx }
func (l leaf) SetInput(<-chan *mirror.Request) {}
func (l leaf) Output() <-chan *mirror.Request  { return nil }
func (l leaf) Children() [][]mirror.Module     { return nil }

func TestGraphHandler(t *testing.T) {
	s := New("", leaf{&mirror.ModuleContext{Type: "sink.http", Name: "my-sink"}})

	rec := httptest.NewRecorder()
	s.graphHandler(rec, httptest.NewRequest(http.MethodGet, "/api/graph", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	b, _ := io.ReadAll(rec.Body)
	require.True(t, strings.HasPrefix(string(b), "digraph"), string(b))
	require.Contains(t, string(b), "my-sink")
}
