package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"nen/internal/actions"
	"nen/internal/ai"
	"nen/internal/container"
	"nen/internal/httpapi"
	"nen/internal/metrics"
	"nen/internal/runtime"
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// postMortemWindow is how long the collector keeps sampling a container after
// it exits, so memory.events (oom_kill) lands in the history.
const postMortemWindow = 15 * time.Second

func cmdDaemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	addr := fs.String("addr", envOr("NEN_ADDR", "127.0.0.1:7070"), "listen address")
	root := fs.String("root", envOr("NEN_ROOT", runtime.DefaultRoot), "state directory")
	interval := fs.Duration("interval", time.Second, "metric sample interval")
	llmBase := fs.String("llm-base", envOr("NEN_LLM_BASE_URL", "http://127.0.0.1:1234/v1"), "OpenAI-compatible base URL")
	llmModel := fs.String("llm-model", envOr("NEN_LLM_MODEL", "local-model"), "model name")
	llmKey := fs.String("llm-key", os.Getenv("NEN_LLM_API_KEY"), "API key")
	noLLM := fs.Bool("no-llm", false, "disable the LLM; rules only")
	if err := fs.Parse(args); err != nil {
		return err
	}

	mgr := container.NewManager(container.NewStore(*root), runtime.Launch, metrics.NewSampler(120))
	if err := mgr.Reconcile(); err != nil {
		return fmt.Errorf("reconcile: %w", err)
	}

	q := actions.NewQueue(filepath.Join(*root, "actions"))

	var client *ai.Client
	if !*noLLM {
		client = ai.NewClient(*llmBase, *llmModel, *llmKey)
	}
	asst := &ai.Assistant{Client: client, Backend: mgr, Queue: q}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go metrics.CollectLoop(ctx, mgr.Sampler, *interval, func() []metrics.Target {
		var targets []metrics.Target
		list, err := mgr.List()
		if err != nil {
			return targets
		}
		for _, st := range list {
			// Keep sampling for a short window after exit: memory.events still
			// holds the OOM counter, and without that post-mortem sample a crash
			// is indistinguishable from an unexplained exit 137. The window is
			// bounded so dead containers cannot evict the live history.
			if st.Status != container.StatusRunning && time.Since(st.StoppedAt) > postMortemWindow {
				continue
			}
			cg := runtime.CgroupPath(st.ID)
			if _, err := os.Stat(cg); err != nil {
				continue
			}
			targets = append(targets, metrics.Target{
				ID:         st.ID,
				CgroupPath: cg,
				PID:        st.PID,
			})
		}
		return targets
	})

	api := httpapi.New(managerBackend{mgr}, asst, q, executor(mgr))
	ui, err := uiHandler()
	if err != nil {
		return err
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			api.ServeHTTP(w, r)
			return
		}
		ui.ServeHTTP(w, r)
	})

	srv := &http.Server{Addr: *addr, Handler: handler}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	log.Printf("nen: listening on http://%s (root=%s llm=%v)", *addr, *root, client != nil)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// executor is the ONLY code path that changes container state on behalf of an
// approved proposal. It is wired into the API, never into the assistant.
func executor(mgr *container.Manager) func(actions.Proposal) error {
	return func(p actions.Proposal) error {
		switch p.Op {
		case actions.OpStart:
			_, err := mgr.Start(p.ContainerID)
			return err
		case actions.OpStop:
			_, err := mgr.Stop(p.ContainerID, 10*time.Second)
			return err
		case actions.OpRestart:
			if _, err := mgr.Stop(p.ContainerID, 10*time.Second); err != nil {
				return err
			}
			_, err := mgr.Start(p.ContainerID)
			return err
		case actions.OpRemove:
			if _, err := mgr.Stop(p.ContainerID, 10*time.Second); err != nil {
				return err
			}
			if err := mgr.Remove(p.ContainerID); err != nil {
				return err
			}
			_ = runtime.RemoveCgroup(p.ContainerID)
			return nil
		case actions.OpTailLogs:
			_, err := mgr.TailLogs(p.ContainerID, 50)
			return err
		}
		return fmt.Errorf("unsupported op %q", p.Op)
	}
}

// managerBackend adapts *container.Manager to httpapi.Backend. The API has no
// opinion about stop grace; the daemon does, so that policy lives here.
type managerBackend struct{ *container.Manager }

func (b managerBackend) Stop(id string) (container.State, error) {
	return b.Manager.Stop(id, 10*time.Second)
}

func cmdDoctor() error {
	for _, line := range runtime.Doctor() {
		fmt.Println(line)
	}
	return nil
}
