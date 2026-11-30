package sink

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io/ioutil"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestFileJSON(t *testing.T) {
	f, err := ioutil.TempFile("/tmp", "http-mirror-test")
	require.NoError(t, err)
	defer os.Remove(f.Name())

	mod, err := NewFile(&mirror.ModuleContext{}, []byte(`{"path": "`+f.Name()+`", "format": "json"}`))
	require.NoError(t, err)

	reqs := []*mirror.Request{
		{
			Method:      mirror.Method_GET,
			Path:        "/index.html",
			HttpVersion: mirror.HTTPVersion_HTTP1_1,
			Headers: map[string]*mirror.HeaderValue{
				"Host": {Values: []string{"127.0.0.1:10080"}},
			},
		},
		{
			Method:      mirror.Method_GET,
			Path:        "/index.css",
			HttpVersion: mirror.HTTPVersion_HTTP1_1,
			Headers: map[string]*mirror.HeaderValue{
				"Host": {Values: []string{"127.0.0.1:10080"}},
			},
		},
	}

	in := make(chan *mirror.Request, len(reqs))
	for _, r := range reqs {
		in <- r
	}

	mod.SetInput(in)
	close(in)

	<-mod.Output()

	contents, err := ioutil.ReadFile(f.Name())
	require.NoError(t, err)

	parts := bytes.Split(contents, []byte{'\n'})
	require.Equal(t, len(reqs), len(parts)-1)
	parts = parts[:len(parts)-1]

	// encoding/json, which this module used to write with, still reads
	// requests without meta.
	for i, part := range parts {
		req := mirror.Request{}
		err := json.Unmarshal(part, &req)
		require.NoError(t, err)
		require.True(t, proto.Equal(reqs[i], &req), "got %v", &req)
	}
}

func requestWithMeta() *mirror.Request {
	return &mirror.Request{
		Time:        timestamppb.New(time.Unix(1700000000, 0)),
		Method:      mirror.Method_POST,
		Path:        "/index.html?a=1",
		HttpVersion: mirror.HTTPVersion_HTTP1_1,
		Headers: map[string]*mirror.HeaderValue{
			"Host": {Values: []string{"127.0.0.1:10080"}},
		},
		Body: []byte("hello"),
		Meta: map[string]*mirror.MetaValue{
			"str":  {Value: &mirror.MetaValue_String_{String_: "v"}},
			"int":  {Value: &mirror.MetaValue_Int{Int: 42}},
			"bool": {Value: &mirror.MetaValue_Bool{Bool: true}},
		},
	}
}

func writeFile(t *testing.T, path, format string, reqs ...*mirror.Request) {
	mod, err := NewFile(&mirror.ModuleContext{}, []byte(`{"path": "`+path+`", "format": "`+format+`"}`))
	require.NoError(t, err)

	in := make(chan *mirror.Request, len(reqs))
	for _, r := range reqs {
		in <- r
	}
	close(in)

	mod.SetInput(in)
	for range mod.Output() {
	}
}

func TestFileProtoWithMeta(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out")
	expected := requestWithMeta()
	writeFile(t, path, "proto", expected, expected)

	contents, err := os.ReadFile(path)
	require.NoError(t, err)

	for i := 0; i < 2; i++ {
		size, n := binary.Uvarint(contents)
		require.Greater(t, n, 0)
		contents = contents[n:]

		req := mirror.Request{}
		require.NoError(t, proto.Unmarshal(contents[:size], &req))
		require.True(t, proto.Equal(expected, &req), "record %d: %v", i, &req)
		contents = contents[size:]
	}
	require.Empty(t, contents)
}

func TestFileJSONWithMeta(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out")
	expected := requestWithMeta()
	writeFile(t, path, "json", expected)

	contents, err := os.ReadFile(path)
	require.NoError(t, err)

	req := mirror.Request{}
	require.NoError(t, protojson.Unmarshal(bytes.TrimSuffix(contents, []byte{'\n'}), &req))
	require.True(t, proto.Equal(expected, &req), "got %v", &req)
}

func TestFileAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out")
	require.NoError(t, os.WriteFile(path, []byte("previous_run\n"), 0o600))

	writeFile(t, path, "json", &mirror.Request{Path: "/a"})

	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "previous_run\n{\"path\":\"/a\"}\n", string(bytes.ReplaceAll(contents, []byte(" "), nil)))
}

func TestFileConfigErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out")
	for name, cfg := range map[string]string{
		"missing path":   `{"format": "json"}`,
		"dynamic path":   `{"path": "` + path + `.{req.path}", "format": "json"}`,
		"unknown format": `{"path": "` + path + `", "format": "xml"}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewFile(&mirror.ModuleContext{}, []byte(cfg))
			require.Error(t, err)
		})
	}
}
