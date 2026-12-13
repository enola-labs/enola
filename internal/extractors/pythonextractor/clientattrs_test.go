package pythonextractor

import (
	"slices"
	"testing"
)

const clientExecutor = `import boto3


class BatchExecutor:
    def start(self, conn, region):
        self.batch = BatchClientHook(aws_conn_id=conn, region_name=region).conn
        self.s3 = boto3.session.Session().client("s3")
        self.cache = dict()
        self.mixed = self.make()
        self.helper = Helper()

    def reset(self):
        self.mixed = boto3.client("sqs")

    def _submit_job(self, job):
        return self.batch.submit_job(**job)

    def attempt(self, jobs):
        for job in jobs:
            self._submit_job(job)

    def upload_all(self, keys):
        for key in keys:
            self.s3.put_bucket_tagging(Bucket=key)

    def local(self, key):
        return self.cache.get(key)

    def unclear(self, job):
        return self.mixed.send_message(job)

    def helped(self, job):
        return self.helper.describe(job)


class EcsExecutor:
    def __init__(self, hook):
        self.ecs = hook.get_client_type(region_name="x")

    def _run_task(self, task):
        return self.ecs.run_task(**task)
`

// A method called on an attribute that holds an SDK client is a request.
func TestCallOnClientAttributeIsIO(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/executor.py": clientExecutor,
	})
	for _, name := range []string{"BatchExecutor._submit_job", "BatchExecutor.attempt", "BatchExecutor.upload_all", "EcsExecutor._run_task"} {
		if !pyIO(pySym(t, ff, name)) {
			t.Errorf("%s must be performs_io: it calls a method on a client", name)
		}
	}
	if got := pyStrings(pySym(t, ff, "BatchExecutor.upload_all").PropAny("calls_in_loop")); !slices.Contains(got, "self.s3.put_bucket_tagging") {
		t.Errorf("upload_all calls_in_loop = %v, want self.s3.put_bucket_tagging as written", got)
	}
	// A dict, an attribute assigned something else too, and a repository class are
	// not clients.
	for _, name := range []string{"BatchExecutor.local", "BatchExecutor.unclear", "BatchExecutor.helped"} {
		if pyIO(pySym(t, ff, name)) {
			t.Errorf("%s must not be performs_io", name)
		}
	}
}
