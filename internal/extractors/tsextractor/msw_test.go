package tsextractor

import "testing"

func TestMSWHandler_IsATestDouble(t *testing.T) {
	for name, tc := range map[string]struct {
		src  string
		want bool
	}{
		"import":                     {"import { http, HttpResponse } from 'msw';\nexport default [http.get('/api/crates', () => HttpResponse.json({}))];\n", true},
		"absolute URL":               {"import {\n  HttpResponse,\n  http,\n} from \"msw\";\nhttp.get('https://docs.rs/crates', () => HttpResponse.json({}));\n", true},
		"renamed":                    {"import { http as mock } from 'msw';\nmock.post('/api/crates', () => {});\n", true},
		"dynamic import":             {"async function start() {\n  let { http, passthrough } = await import('msw');\n  worker.use(http.get('/fonts/a', passthrough));\n}\n", true},
		"version 1":                  {"const { rest } = require('msw');\nrest.get('/api/crates', () => {});\n", true},
		"another client in the file": {"import { http } from 'msw';\nimport axios from 'axios';\naxios.get('/api/crates');\n", false},
		"another http":               {"import { http } from './client';\nhttp.get('/api/crates');\n", false},
		"other name of msw":          {"import { delay } from 'msw';\nimport { http } from './client';\nhttp.get('/api/crates');\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			out := extractHTTPClientFacts([]byte(tc.src), "src/handlers/a.ts")
			if len(out) != 1 {
				t.Fatalf("got %d routes, want 1: %+v", len(out), out)
			}
			if got := out[0].PropBool("test_double"); got != tc.want {
				t.Errorf("test_double = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTestDoublePath(t *testing.T) {
	for path, want := range map[string]bool{
		"app/mirage/config.js": true, "src/msw/a.ts": true, "src/__mocks__/a.ts": true,
		"packages/crates-io-msw/handlers/a.ts": true,
		"src/mswitch/a.ts":                     false, "src/handlers/msw.ts": false, "src/api/a.ts": false,
	} {
		if got := testDoublePath(path); got != want {
			t.Errorf("testDoublePath(%q) = %v, want %v", path, got, want)
		}
	}
}
