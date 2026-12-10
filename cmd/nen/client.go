package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"nen/internal/actions"
	"nen/internal/ai"
	"nen/internal/anomaly"
	"nen/internal/container"
)

func baseURL() string { return envOr("NEN_ADDR", "http://127.0.0.1:7070") }

// apiDo performs a request and decodes the JSON response into out (if non-nil).
func apiDo(method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, baseURL()+path, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach daemon at %s: %w", baseURL(), err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("%s %s: %s", method, path, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func cmdCreate(args []string) error {
	fs := flag.NewFlagSet("create", flag.ExitOnError)
	id := fs.String("id", "", "container id (required)")
	rootfs := fs.String("rootfs", "", "rootfs path (required)")
	mem := fs.Int64("mem", 0, "memory limit in bytes (0 = unlimited)")
	cpu := fs.String("cpu", "", `cgroup v2 cpu.max, e.g. "50000 100000"`)
	pids := fs.Int64("pids", 0, "max pids (0 = unlimited)")
	host := fs.String("hostname", "", "UTS hostname (defaults to id)")

	// Split at "--" so the container command is untouched by flag parsing.
	flagArgs, cmd := args, []string{"/bin/sh"}
	for i, a := range args {
		if a == "--" {
			flagArgs = args[:i]
			cmd = args[i+1:]
			break
		}
	}
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	if *id == "" || *rootfs == "" {
		return errors.New("-id and -rootfs are required")
	}

	spec := container.Spec{
		ID: *id, Rootfs: *rootfs, Command: cmd, Hostname: *host,
		MemMax: *mem, CPUMax: *cpu, PidsMax: *pids,
	}
	var st container.State
	if err := apiDo(http.MethodPost, "/v1/containers", spec, &st); err != nil {
		return err
	}
	fmt.Printf("created %s (%s)\n", st.ID, st.Status)
	return nil
}

func cmdStart(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: nen start NAME")
	}
	var st container.State
	if err := apiDo(http.MethodPost, "/v1/containers/"+args[0]+"/start", nil, &st); err != nil {
		return err
	}
	fmt.Printf("%s is %s (pid %d)\n", st.ID, st.Status, st.PID)
	return nil
}

func cmdStop(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: nen stop NAME")
	}
	var st container.State
	if err := apiDo(http.MethodPost, "/v1/containers/"+args[0]+"/stop", nil, &st); err != nil {
		return err
	}
	fmt.Printf("%s is %s (exit %d)\n", st.ID, st.Status, st.ExitCode)
	return nil
}

func cmdRemove(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: nen rm NAME")
	}
	if err := apiDo(http.MethodDelete, "/v1/containers/"+args[0], nil, nil); err != nil {
		return err
	}
	fmt.Printf("removed %s\n", args[0])
	return nil
}

func cmdPs() error {
	var list []container.State
	if err := apiDo(http.MethodGet, "/v1/containers", nil, &list); err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Println("no containers")
		return nil
	}
	fmt.Printf("%-12s %-10s %8s %6s %8s\n", "ID", "STATUS", "PID", "EXIT", "RESTARTS")
	for _, st := range list {
		fmt.Printf("%-12s %-10s %8d %6d %8d\n", st.ID, st.Status, st.PID, st.ExitCode, st.Restarts)
	}
	return nil
}

func cmdLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	n := fs.Int("n", 50, "number of lines")
	if len(args) == 0 {
		return errors.New("usage: nen logs NAME [-n 50]")
	}
	id := args[0]
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	var out struct {
		Lines []string `json:"lines"`
	}
	if err := apiDo(http.MethodGet, fmt.Sprintf("/v1/containers/%s/logs", id), nil, &out); err != nil {
		return err
	}
	if len(out.Lines) > *n {
		out.Lines = out.Lines[len(out.Lines)-*n:]
	}
	for _, l := range out.Lines {
		fmt.Println(l)
	}
	return nil
}

func cmdFindings(args []string) error {
	path := "/v1/findings"
	if len(args) == 1 {
		path = "/v1/containers/" + args[0] + "/findings"
	}
	var fs []anomaly.Finding
	if err := apiDo(http.MethodGet, path, nil, &fs); err != nil {
		return err
	}
	if len(fs) == 0 {
		fmt.Println("no findings")
		return nil
	}
	for _, f := range fs {
		fmt.Printf("[%s] %-14s %s: %s\n", f.Severity, f.Rule, f.ContainerID, f.Message)
	}
	return nil
}

func cmdAsk(args []string) error {
	fs := flag.NewFlagSet("ask", flag.ExitOnError)
	cid := fs.String("c", "", "container id to focus on")
	if err := fs.Parse(args); err != nil {
		return err
	}
	question := strings.Join(fs.Args(), " ")
	if question == "" {
		return errors.New(`usage: nen ask -c NAME "why is web-1 using 100% cpu?"`)
	}

	var ans ai.Answer
	body := map[string]string{"question": question, "container_id": *cid}
	if err := apiDo(http.MethodPost, "/v1/ask", body, &ans); err != nil {
		return err
	}
	fmt.Printf("[%s]\n%s\n", ans.Source, ans.Summary)
	if ans.LikelyCause != "" {
		fmt.Printf("\nlikely cause: %s\n", ans.LikelyCause)
	}
	if len(ans.Evidence) > 0 {
		fmt.Println("\nevidence:")
		for _, e := range ans.Evidence {
			fmt.Println("  -", e)
		}
	}
	if len(ans.Recommendations) > 0 {
		fmt.Println("\nrecommendations:")
		for _, r := range ans.Recommendations {
			fmt.Println("  -", r)
		}
	}
	if len(ans.Proposals) > 0 {
		fmt.Println("\nproposed operations (pending approval):")
		for _, p := range ans.Proposals {
			fmt.Printf("  %s %s - %s\n", p.Op, p.ContainerID, p.Reason)
		}
		fmt.Println("\nrun `nen actions` to see ids, then `nen approve ID`")
	}
	return nil
}

func cmdActions() error {
	var list []actions.Pending
	if err := apiDo(http.MethodGet, "/v1/actions", nil, &list); err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Println("no pending actions")
		return nil
	}
	for _, p := range list {
		fmt.Printf("%s  %-8s %-12s %-9s %s\n", p.ID, p.Proposal.Op, p.Proposal.ContainerID, p.Status, p.Proposal.Reason)
	}
	return nil
}

func cmdApprove(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: nen approve ID")
	}
	var p actions.Pending
	if err := apiDo(http.MethodPost, "/v1/actions/"+args[0]+"/approve", nil, &p); err != nil {
		return err
	}
	fmt.Printf("%s %s -> %s\n", p.Proposal.Op, p.Proposal.ContainerID, p.Status)
	return nil
}

func cmdReject(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: nen reject ID")
	}
	var p actions.Pending
	if err := apiDo(http.MethodPost, "/v1/actions/"+args[0]+"/reject", nil, &p); err != nil {
		return err
	}
	fmt.Printf("%s %s -> %s\n", p.Proposal.Op, p.Proposal.ContainerID, p.Status)
	return nil
}

func cmdUI(args []string) error {
	fmt.Printf("open %s/ in a browser (the daemon serves it)\n", baseURL())
	return nil
}
