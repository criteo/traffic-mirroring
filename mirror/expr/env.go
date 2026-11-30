package expr

import (
	"net/http"

	"github.com/criteo/traffic-mirroring/mirror"
	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
)

var (
	env *cel.Env
)

type customLib struct{}

func (customLib) CompileOptions() []cel.EnvOption {
	reqType := cel.ObjectType("mirror.Request")
	opts := []cel.EnvOption{
		cel.Types(&mirror.Request{}),
		cel.Variable("req", reqType),
		cel.Function("header",
			cel.MemberOverload(
				"request_header_string",
				[]*cel.Type{reqType, cel.StringType},
				cel.StringType,
				cel.BinaryBinding(header),
			),
		),
	}
	for name, v := range mirror.Method_value {
		opts = append(opts, cel.Constant(name, cel.IntType, types.Int(v)))
	}
	for name, v := range mirror.HTTPVersion_value {
		opts = append(opts, cel.Constant(name, cel.IntType, types.Int(v)))
	}
	return opts
}

func (customLib) ProgramOptions() []cel.ProgramOption {
	return nil
}

// header returns the first value of a request header, or "" when the
// request doesn't have it. It used to dereference a nil *HeaderValue for a
// missing header, which failed the evaluation.
func header(lhs, rhs ref.Val) ref.Val {
	req := lhs.Value().(*mirror.Request)
	name := string(rhs.(types.String))

	v, ok := req.Headers[name]
	if !ok {
		// Sources store canonical names ("User-Agent"), and HTTP header
		// names are case-insensitive: req.header('user-agent') works too.
		v = req.Headers[http.CanonicalHeaderKey(name)]
	}
	if len(v.GetValues()) == 0 {
		return types.String("")
	}

	return types.String(v.GetValues()[0])
}

func init() {
	e, err := cel.NewEnv(cel.Lib(customLib{}))
	if err != nil {
		panic(err)
	}

	env = e
}
