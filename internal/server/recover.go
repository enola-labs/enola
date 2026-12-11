package server

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// recoverMiddleware turns a panic in a request handler into a failed call. The SDK
// runs each request on a goroutine of its own and recovers nothing, so a nil
// dereference in one tool used to end the process: over stdio the agent lost every
// tool until it reconnected, and a served instance dropped every client's session.
// It is the innermost middleware, so the others see an ordinary failed call. A panic
// in a goroutine a tool starts itself is out of its reach.
func recoverMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, err error) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			name := method
			if params, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok && params != nil {
				name = params.Name
			}
			log.Printf("[server] %s panicked: %v\n%s", name, v, debug.Stack())
			msg := fmt.Sprintf("enola hit an internal error in %s and did not answer: %v. The server is still running; "+
				"this is a bug in enola, please report it with the arguments of this call.", name, v)
			if method == "tools/call" {
				result, err = errorResult(msg), nil
				return
			}
			result, err = nil, fmt.Errorf("%s", msg)
		}()
		return next(ctx, method, req)
	}
}
