package pythonextractor

import "testing"

// Building an object from an HTTP-client module is not I/O; a request through it is,
// and so is opening a client, whose requests go through a name nothing types.
func TestPyHTTPClientClassIsNotIO(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"p.py": `import aiohttp
import requests


def build(status):
    r = requests.Response()
    r.status_code = status
    return r


def build_all(statuses):
    return [build(s) for s in statuses]


def timeout():
    return requests.exceptions.Timeout("slow")


def fetch(url):
    return requests.get(url)


def through_session(url):
    with requests.Session() as session:
        return session.request("GET", url)


async def through_client(url):
    async with aiohttp.ClientSession() as session:
        return await session.request("GET", url)
`,
	})
	want := map[string]bool{"p.build": false, "p.build_all": false, "p.timeout": false, "p.fetch": true, "p.through_session": true, "p.through_client": true}
	seen := map[string]bool{}
	for _, f := range ff {
		w, ok := want[f.Name]
		if !ok || f.Kind != "symbol" {
			continue
		}
		seen[f.Name] = true
		_, io := f.Props["performs_io"]
		if io != w {
			t.Errorf("%s performs_io = %v, want %v (props %v)", f.Name, io, w, f.Props)
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("saw %v, want %v", seen, want)
	}
}
