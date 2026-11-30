package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/CyL-Cly/CodexRM-Agent/agent"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == phoneMCPMode {
		if err := runPhoneMCP(os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if actual := os.Getenv(phoneCodexEnv); actual != "" && len(os.Args) > 1 && os.Args[1] == "-c" {
		self, err := os.Executable()
		if err != nil {
			log.Fatal(err)
		}
		args := phoneCodexArgs(os.Args[1:], self, os.Getenv(phoneSocketEnv))
		_ = os.Unsetenv(phoneCodexEnv)
		_ = os.Unsetenv(phoneSocketEnv)
		log.Fatal(execLocalCodex(actual, args))
	}
	if len(os.Args) != 4 {
		log.Fatal("usage: codexrm-android-local <codex executable> <agent state dir> <workspace>")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	codex := os.Args[1]
	if phoneSocketPattern.MatchString(os.Getenv(phoneSocketEnv)) {
		var err error
		if err = os.Setenv(phoneCodexEnv, codex); err != nil {
			log.Fatal(err)
		}
		if codex, err = os.Executable(); err != nil {
			log.Fatal(err)
		}
	}
	err := agent.RunLocal(ctx, agent.Config{
		CodexPath: codex, DataDir: os.Args[2], Cwd: os.Args[3], Name: "本机 Codex", AllowFileManagement: true,
	}, os.Stdin, os.Stdout)
	if err != nil {
		log.Fatal(err)
	}
}
