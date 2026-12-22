// SPDX-FileCopyrightText: Copyright (c) 2026 Jarrett Simerson
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"time"

	"nvpair-shared/engines"
)

const maxInstallGuide = "https://max.modular.com/packages/"

// A suffix such as .dev or rc marks a pre-release, which PAIR never offers.
var stableMax = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

type maxInstall struct {
	Version string   `json:"version"`
	Tags    []string `json:"tags"` // The PEP 425 wheel tags this Python accepts.
}

// installedMax reads package metadata from MAX's own Python environment.
func installedMax(ctx context.Context, bin string) (maxInstall, error) {
	python, err := vllmPython(bin)
	if err != nil {
		return maxInstall{}, err
	}
	const probe = `import json
from importlib.metadata import version
from packaging.tags import sys_tags
print(json.dumps({"version": version("max"), "tags": [str(t) for t in sys_tags()]}))`
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-I", "-c", probe)
	configureSysProcAttr(cmd)
	output, err := cmd.Output()
	if err != nil {
		return maxInstall{}, fmt.Errorf("read installed MAX package metadata: %w", err)
	}
	var installed maxInstall
	return installed, json.Unmarshal(output, &installed)
}

// newerMaxRelease returns PyPI's current stable MAX if it is newer than
// installed and has a wheel for one of tags, or "". Nil tags skip the wheel
// test, for a server whose Python PAIR cannot read.
func (e *Executor) newerMaxRelease(ctx context.Context, installed string, tags []string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://pypi.org/pypi/max/json", nil)
	if err != nil {
		return "", err
	}
	var index struct {
		Info struct{ Version string }
		URLs []struct {
			Filename string
			Yanked   bool
		}
	}
	if err := readEngineVersionJSON(e.client, req, &index); err != nil {
		return "", fmt.Errorf("check MAX releases: %w", err)
	}
	target := index.Info.Version
	if !stableMax.MatchString(target) {
		return "", nil
	}
	// Both projects use Python versions, so vLLM's comparison applies.
	older, err := vllmVersions{Core: installed}.olderPackage(target, false)
	if err != nil {
		return "", fmt.Errorf("compare MAX %q with %q: %w", installed, target, err)
	}
	if older == "" {
		return "", nil
	}
	for _, wheel := range index.URLs {
		if !wheel.Yanked && (tags == nil || wheelMatches(wheel.Filename, "max-"+target, tags)) {
			return target, nil
		}
	}
	return "", nil
}

func (e *Executor) CheckMaxUpdate(ctx context.Context) (*EngineUpdateInfo, error) {
	return e.checkInstalledEngineUpdate(ctx, engines.NameMax, e.checkMaxRelease)
}

func (e *Executor) checkMaxRelease(ctx context.Context, st *engineState, snapshot engineUpdateSnapshot) (*EngineUpdateInfo, error) {
	if snapshot.processPath != "" && !isOurEngineImage(snapshot.processPath, snapshot.binPath) {
		return nil, nil
	}
	var installed maxInstall
	var err error
	if snapshot.adopted {
		err = e.readRunningEngineVersion(ctx, snapshot.port, "/version", &installed)
	} else {
		installed, err = installedMax(ctx, snapshot.binPath)
	}
	if err != nil {
		return nil, err
	}
	target, err := e.newerMaxRelease(ctx, installed.Version, installed.Tags)
	if err != nil || target == "" {
		return nil, err
	}
	offer := &EngineUpdateInfo{
		CurrentVersion: installed.Version, LatestVersion: target, InstallType: "managed",
		ReleaseURL: "https://pypi.org/project/max/" + target + "/",
	}
	if snapshot.adopted || !managedVenvBinary(st, snapshot.binPath) {
		offer.InstallType, offer.DownloadURL = "external", maxInstallGuide
	}
	return offer, nil
}

func (e *Executor) UpdateMax(ctx context.Context) error {
	return e.withEngineUpdate(ctx, engines.NameMax, e.updateMax)
}

func (e *Executor) updateMax(ctx context.Context, st *engineState) error {
	bin, _, err := e.managedUpdateTarget(ctx, st, managedVenvBinary)
	if err != nil {
		return err
	}
	guard, err := lockEngineInstall(st.installDir)
	if err != nil {
		return err
	}
	defer guard.Close()
	installed, err := installedMax(ctx, bin)
	if err != nil {
		return err
	}
	target, err := e.newerMaxRelease(ctx, installed.Version, installed.Tags)
	if err != nil || target == "" {
		return err
	}
	recipe := *st.bundledInstall
	last := len(recipe.Run) - 1
	if last < 1 || recipe.Run[last-1] != "{install_dir}" {
		return errors.New("unexpected managed MAX installer")
	}
	recipe.Run = append(slices.Clone(recipe.Run[:last]), target)
	return e.applyVenvUpdate(ctx, st, guard, &recipe, bin, func(ctx context.Context) error {
		candidate, err := installedMax(ctx, bin)
		if err != nil {
			return err
		}
		if candidate.Version != target {
			return fmt.Errorf("installed MAX %s does not match the offered release %s", candidate.Version, target)
		}
		return nil
	}, func(ctx context.Context) error {
		if err := e.testMaxRequest(ctx, st); err != nil {
			return fmt.Errorf("MAX %s started but failed a test request: %w", target, err)
		}
		return nil
	}, func(ctx context.Context) bool {
		original, err := installedMax(ctx, bin)
		return err == nil && original.Version == installed.Version
	})
}

// maxTestRequest returns the request that checks the task MAX serves, or an
// empty path for a task that has no short request.
func maxTestRequest(args []string, model string) (path string, body map[string]any) {
	task, _ := launchFlagValue(args, "--task")
	switch task {
	case "", "text_generation":
		// More than one token, so the check covers prefill and decode.
		return "/v1/completions", map[string]any{"model": model, "prompt": "Hello", "max_tokens": 8}
	case "embeddings_generation":
		return "/v1/embeddings", map[string]any{"model": model, "input": "Hello"}
	}
	return "", nil
}

// testMaxRequest sends a running MAX one short request. MAX can pass its health
// check and still stop on the first request, for example when it runs out of
// GPU memory. A refused request (4xx) passes: MAX is up and answered.
func (e *Executor) testMaxRequest(ctx context.Context, st *engineState) error {
	ctx, cancel := context.WithTimeout(ctx, e.testRequestTimeout)
	defer cancel()
	st.mu.Lock()
	running, awaitingModel, port, stopping := st.running, st.awaitingModel, st.port, st.stopsWaiting > 0
	// doStart cleared its own callback, so Stop needs this one.
	st.startCancel = cancel
	st.mu.Unlock()
	defer func() {
		st.mu.Lock()
		st.startCancel = nil
		st.mu.Unlock()
	}()
	if stopping || e.shuttingDown.Load() {
		return context.Canceled
	}
	if awaitingModel {
		return nil
	}
	if !running {
		return errors.New("MAX stopped")
	}
	launch, err := launchForState(st, port, false)
	if err != nil {
		return err
	}
	models, err := e.servingModels(ctx, st, engines.NameMax)
	if err != nil {
		return err
	}
	if len(models) == 0 {
		return errors.New("MAX reports no model")
	}
	path, body := maxTestRequest(launch.Args, models[0])
	if path == "" {
		return nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Close = true
	// The answer arrives when generation ends, so only ctx limits the wait.
	resp, err := newEngineHTTPClient(0).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return err
	}
	if resp.StatusCode >= http.StatusInternalServerError {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
