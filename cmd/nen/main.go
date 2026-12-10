package main

import (
	"fmt"
	"os"

	"nen/internal/runtime"
)

func usage() {
	fmt.Fprintf(os.Stderr, `nen - lightweight linux container runtime

usage:
  nen daemon [-addr 127.0.0.1:7070] [-root /var/lib/nen] [-no-llm]
  nen doctor
  nen create -id NAME -rootfs PATH [-mem BYTES] [-cpu "50000 100000"] [-pids N] [-- CMD...]
  nen start NAME | nen stop NAME | nen rm NAME
  nen ps | nen logs NAME [-n 100] | nen findings [NAME]
  nen ask -c NAME QUESTION...
  nen actions | nen approve ID | nen reject ID
  nen ui
`)
}

func main() {
	// Container init entrypoint: never dispatch, just run.
	if len(os.Args) > 1 && os.Args[1] == runtime.ChildArg {
		if err := runtime.RunChild(os.Getenv(runtime.ChildEnv)); err != nil {
			fmt.Fprintf(os.Stderr, "nen child: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	var err error
	rest := os.Args[2:]
	switch os.Args[1] {
	case "daemon":
		err = cmdDaemon(rest)
	case "doctor":
		err = cmdDoctor()
	case "create":
		err = cmdCreate(rest)
	case "start":
		err = cmdStart(rest)
	case "stop":
		err = cmdStop(rest)
	case "rm":
		err = cmdRemove(rest)
	case "ps":
		err = cmdPs()
	case "logs":
		err = cmdLogs(rest)
	case "findings":
		err = cmdFindings(rest)
	case "ask":
		err = cmdAsk(rest)
	case "actions":
		err = cmdActions()
	case "approve":
		err = cmdApprove(rest)
	case "reject":
		err = cmdReject(rest)
	case "ui":
		err = cmdUI(rest)
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "nen:", err)
		os.Exit(1)
	}
}
