package ai

// Code explains one exit status in plain language. This table is why the
// assistant can say something useful with no LLM available.
type Code struct {
	Name    string
	Meaning string
	Cause   string
}

var exitCodes = map[int]Code{
	0:   {"OK", "clean exit", "the process returned 0; the container stopped on purpose or finished its work"},
	1:   {"EPERM", "generic application failure", "the app exited 1 on its own; check its log tail for the real error"},
	2:   {"ENOENT", "missing file or malformed arguments", "the entrypoint referenced a path or flag that does not exist in the rootfs"},
	12:  {"ENOMEM", "allocation failed", "the process asked for memory it could not get; check MemMax"},
	13:  {"EACCES", "permission denied", "a file is not readable/executable by uid 0 inside an overlayfs mount"},
	24:  {"EMFILE", "too many open files", "fp ulimit exhausted; a leak or the nofile limit is too low"},
	126: {"NOPERM_EXEC", "command found but not executable", "wrong file mode on the entrypoint, or a script without a valid shebang"},
	127: {"NOT_FOUND", "command not found", "the entrypoint is not in the rootfs PATH; verify with a shell inside the container"},
	130: {"SIGINT", "interrupted", "SIGINT (ctrl-c) reached the process"},
	137: {"SIGKILL", "killed with SIGKILL, typically OOM", "128+9. Either the cgroup OOM killer fired or someone ran kill -9; check memory.max and memory.events"},
	139: {"SIGSEGV", "segmentation fault", "128+11. Bad memory access in the workload; often a native dependency mismatch"},
	143: {"SIGTERM", "terminated politely", "128+15. This is the normal result of an operator-initiated stop"},
}

func ExplainExit(code int) (Code, bool) {
	c, ok := exitCodes[code]
	return c, ok
}
