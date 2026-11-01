// SPDX-FileCopyrightText: Copyright (c) 2026 Jarrett Simerson
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"nvpair-shared/engines"
)

// qaicDockerTimeout bounds the Docker check, so a hung daemon cannot hold an
// install or a start.
const qaicDockerTimeout = 5 * time.Second

// checkQAICHostNow runs the full readiness check, Docker included.
func checkQAICHostNow() (qaicHostReady, []qaicHostProblem) {
	return currentQAICHost(dockerUsable())
}

// dockerUsable reports whether this user can reach the Docker daemon without
// sudo. Its error is the user-facing message.
func dockerUsable() error {
	if _, err := exec.LookPath("docker"); err != nil {
		return errors.New("Docker is not installed.")
	}
	ctx, cancel := context.WithTimeout(context.Background(), qaicDockerTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").CombinedOutput()
	if err != nil {
		if detail := strings.TrimSpace(string(out)); detail != "" {
			return fmt.Errorf("This user cannot reach the Docker daemon: %s", detail)
		}
		return fmt.Errorf("This user cannot reach the Docker daemon: %v.", err)
	}
	return nil
}

// qaicGate refuses an install or a start of the Qualcomm engine that this host
// cannot support. model is the model to start, or "" for an install. Other
// engines pass through unchecked.
func (e *Executor) qaicGate(engine, model string) error {
	return e.qaicCheck(engine, model, true)
}

// qaicCheck is qaicGate with Docker optional: a pull downloads a QPC and does
// not run the container.
func (e *Executor) qaicCheck(engine, model string, needDocker bool) error {
	if engine != engines.NameQaic {
		return nil
	}
	ready, problems := e.qaicHost()
	var blocking []string
	var p2p *qaicHostProblem
	for i, p := range problems {
		switch {
		case p.Check == qaicCheckP2P:
			p2p = &problems[i]
		case p.Blocking && (needDocker || p.Check != qaicCheckDocker):
			blocking = append(blocking, p.Message+" "+p.Fix)
		}
	}
	if len(blocking) > 0 {
		return errors.New(strings.Join(blocking, " "))
	}
	if model == "" {
		return nil
	}
	entries, err := qaicCatalogEntries()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Model != model {
			continue
		}
		if entry.Devices > ready.SoCCount {
			return fmt.Errorf("%s is compiled for %d SoCs, and this card has %d that answered.", model, entry.Devices, ready.SoCCount)
		}
		if entry.Devices > 1 && !ready.P2PAllowed {
			reason := "The card's SoCs cannot reach each other."
			if p2p != nil {
				reason = p2p.Message + " " + p2p.Fix
			}
			return fmt.Errorf("%s needs %d SoCs that reach each other. %s", model, entry.Devices, reason)
		}
	}
	return nil
}

// selectedLaunchModel is the model that a one-model engine's saved launch text
// names, or "" when it names none.
func (e *Executor) selectedLaunchModel(engine string, st *engineState) string {
	flag := modelLaunchFlag(st.manifest)
	if flag == "" {
		return ""
	}
	tokens, err := parseLaunchText(e.launchStateLocked(engine, st).LaunchText)
	if err != nil {
		return ""
	}
	model, _ := launchFlagValue(tokens, flag)
	return model
}
