package expr

import (
	"testing"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/stretchr/testify/require"
)

var testCases = map[string]interface{}{
	"abc":         "abc",
	"abc{1}":      "abc1",
	"{1}abc":      "1abc",
	"{1}abc{1}":   "1abc1",
	"a{1}abc{1}a": "a1abc1a",

	"{1}":     int64(1),
	"{true}":  true,
	"{false}": false,

	"{req.path}":                    "/index.html",
	"{req.method == GET}":           true,
	`{req.header("Host")}`:          "www.google.com",
	`{req.header("host")}`:          "www.google.com",
	`{req.header("X-Missing")}`:     "",
	`{req.method == POST}`:          false,
	`{req.http_version == HTTP1_1}`: true,
	`{req.meta.key1.int}`:           int64(42),
}

func TestParseTmpl(t *testing.T) {
	r := &mirror.Request{
		Method:      mirror.Method_GET,
		HttpVersion: mirror.HTTPVersion_HTTP1_1,
		Path:        "/index.html",
		Headers: map[string]*mirror.HeaderValue{
			"Host": {Values: []string{"www.google.com"}},
		},
		Meta: map[string]*mirror.MetaValue{
			"key1": {Value: &mirror.MetaValue_Int{Int: 42}},
		},
	}

	for str, expected := range testCases {
		t.Run(str, func(t *testing.T) {
			f, err := ParseTmpl(str)
			require.NoError(t, err)

			v, err := f.Eval(r)
			require.NoError(t, err)

			require.Equal(t, expected, v)
		})
	}
}

func TestTypes(t *testing.T) {
	for str, expected := range map[string]Type{
		"{1}":                  TypeNumber,
		"{1.5}":                TypeNumber,
		"{req.meta.rps.int}":   TypeNumber,
		"{req.path}":           TypeString,
		"a{req.path}":          TypeString,
		`{req.header("Host")}`: TypeString,
		"{req.method == GET}":  TypeBool,
		"{req.meta.flag.bool}": TypeBool,
	} {
		e, err := ParseTmpl(str)
		require.NoError(t, err, str)
		require.Equal(t, expected, e.Type(), str)
	}
}
