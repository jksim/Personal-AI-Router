// SPDX-FileCopyrightText: Copyright (c) 2026 Jarrett Simerson
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	settings "nvpair-shared/enginesettings"
)

func gateExecutor(t *testing.T, host func() (qaicHostReady, []qaicHostProblem)) *Executor {
	t.Helper()
	e := NewExecutor(loadWithOverrides(t, t.TempDir()), NewReporter(nil), nil, filepath.Join(t.TempDir(), "engine-bin"))
	e.qaicHost = host
	return e
}

func readyFour() (qaicHostReady, []qaicHostProblem) {
	return qaicHostReady{CardPresent: true, CardAnswered: true, NodesOpen: true, DockerUsable: true, SoCCount: 4, P2PAllowed: true}, nil
}

func TestQaicInstallRefusedWhenTheCardDidNotAnswer(t *testing.T) {
	e := gateExecutor(t, func() (qaicHostReady, []qaicHostProblem) {
		return qaicHostReady{CardPresent: true, NodesOpen: true, DockerUsable: true},
			[]qaicHostProblem{{Message: "The card did not answer from 0000:ce:00.0.", Fix: "Make sure the card is powered on.", Blocking: true}}
	})

	err := e.Install(context.Background(), "qaic")
	if err == nil || !strings.Contains(err.Error(), "did not answer") || !strings.Contains(err.Error(), "powered on") {
		t.Fatalf("Install() error = %v, want the problem and its fix", err)
	}
	found := false
	for _, reported := range e.reporter.snapshot() {
		found = found || (reported.ID == installFailedID("qaic") && reported.EngineType == "qaic" && strings.Contains(reported.Message, "did not answer"))
	}
	if !found {
		t.Fatalf("reported = %+v, want an install failure for qaic", e.reporter.snapshot())
	}
}

func TestQaicGateIgnoresOtherEngines(t *testing.T) {
	e := gateExecutor(t, func() (qaicHostReady, []qaicHostProblem) {
		t.Fatal("the Qualcomm host check ran for another engine")
		return qaicHostReady{}, nil
	})
	if err := e.qaicGate("max", "HuggingFaceTB/SmolLM2-135M-Instruct"); err != nil {
		t.Fatalf("qaicGate(max) = %v, want nil", err)
	}
}

func TestQaicGateAcceptsAModelThatFits(t *testing.T) {
	e := gateExecutor(t, readyFour)
	if err := e.qaicGate("qaic", "Qwen/Qwen3-30B-A3B"); err != nil {
		t.Fatalf("qaicGate() = %v, want nil on a ready 4-SoC host", err)
	}
}

func TestQaicGateRefusesAModelNeedingMoreSoCs(t *testing.T) {
	e := gateExecutor(t, func() (qaicHostReady, []qaicHostProblem) {
		ready, _ := readyFour()
		ready.SoCCount = 2
		return ready, nil
	})
	err := e.qaicGate("qaic", "Qwen/Qwen3-30B-A3B")
	if err == nil || !strings.Contains(err.Error(), "4 SoCs") || !strings.Contains(err.Error(), "2") {
		t.Fatalf("qaicGate() = %v, want a refusal naming 4 SoCs needed and 2 present", err)
	}
}

func TestQaicGateRefusesAMultiSoCModelWithoutP2P(t *testing.T) {
	e := gateExecutor(t, func() (qaicHostReady, []qaicHostProblem) {
		ready, _ := readyFour()
		ready.P2PAllowed = false
		return ready, []qaicHostProblem{{Message: "The card's SoCs cannot reach each other.", Fix: "Add the kernel parameter pci=disable_acs_redir=0000:cb:00.0 and reboot.", Check: qaicCheckP2P}}
	})
	err := e.qaicGate("qaic", "Qwen/Qwen3-30B-A3B")
	if err == nil || !strings.Contains(err.Error(), "disable_acs_redir") {
		t.Fatalf("qaicGate() = %v, want the ACS problem and its fix", err)
	}
}

// A start, and so a model switch, checks the model the saved launch text
// names. On a 2-SoC host a 4-SoC QPC is refused, which makes a switch to it
// fail and the previous model come back.
func TestQaicGateChecksTheModelInTheSavedLaunch(t *testing.T) {
	e := gateExecutor(t, func() (qaicHostReady, []qaicHostProblem) {
		ready, _ := readyFour()
		ready.SoCCount = 2
		return ready, nil
	})
	e.overrideDir = t.TempDir()
	state, err := e.LaunchSettings("qaic")
	if err != nil {
		t.Fatal(err)
	}
	text, _, err := withLaunchFlag(state.LaunchText, "--model", "Qwen/Qwen3-30B-A3B")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.ConfigureLaunch(t.Context(), settings.Configure{
		Engine: "qaic", Settings: settings.Config{ServerPort: state.ServerPort, LaunchText: text},
	}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	st, err := e.state("qaic")
	if err != nil {
		t.Fatal(err)
	}

	st.lockOperation()
	model := e.selectedLaunchModel("qaic", st)
	st.unlockOperation()

	if model != "Qwen/Qwen3-30B-A3B" {
		t.Fatalf("selected model = %q, want the --model value of the saved launch", model)
	}
	if err := e.qaicGate("qaic", model); err == nil || !strings.Contains(err.Error(), "4 SoCs") {
		t.Fatalf("qaicGate() = %v, want the 4-SoC QPC refused on 2 SoCs", err)
	}
}

func TestQaicGateRefusesAMultiSoCModelWithoutAP2PProblem(t *testing.T) {
	e := gateExecutor(t, func() (qaicHostReady, []qaicHostProblem) {
		ready, _ := readyFour()
		ready.P2PAllowed = false
		return ready, nil
	})
	if err := e.qaicGate("qaic", "Qwen/Qwen3-30B-A3B"); err == nil || !strings.Contains(err.Error(), "reach each other") {
		t.Fatalf("qaicGate() = %v, want a refusal even with no P2P problem in the list", err)
	}
}
