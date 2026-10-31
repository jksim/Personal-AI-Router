// SPDX-FileCopyrightText: Copyright (c) 2026 Jarrett Simerson
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/base64"
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"nvpair-shared/engines"
)

func qaicInstallRun(t *testing.T) []string {
	t.Helper()
	reg := NewRegistry()
	if err := reg.LoadFS(bundledManifests, "manifests"); err != nil {
		t.Fatalf("load bundled manifests: %v", err)
	}
	m, ok := reg.Get("qaic")
	if !ok {
		t.Fatal("bundled qaic manifest missing")
	}
	return m.Platforms["linux/amd64"].Install.Run
}

// TestQaicManifestCarriesTheLauncher keeps the base64 launcher in qaic.json
// identical to launchers/qaic-serve.sh, the copy people read and review.
func TestQaicManifestCarriesTheLauncher(t *testing.T) {
	run := qaicInstallRun(t)
	encoded, err := base64.StdEncoding.DecodeString(run[len(run)-1])
	if err != nil {
		t.Fatalf("decode the launcher: %v", err)
	}
	source, err := os.ReadFile("launchers/qaic-serve.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(encoded, source) {
		t.Fatal("qaic.json's launcher differs from launchers/qaic-serve.sh; regenerate the base64")
	}
}

// TestQaicInstallUsesOnlyPositionalParameters guards against the engine
// manager expanding a named $VAR in an install argument to its own empty
// environment value.
func TestQaicInstallUsesOnlyPositionalParameters(t *testing.T) {
	for _, arg := range qaicInstallRun(t) {
		if unixEnvRe.MatchString(arg) {
			t.Fatalf("install argument %q has a named variable the engine manager would expand", arg)
		}
	}
}

// The Qualcomm engine serves one QPC per process, so it uses upstream's
// one-model actions, like vLLM and MAX. Its inventory is the QPC store, read
// by a command, not the Hugging Face cache.
func TestQaicManifest_UsesTheOneModelActions(t *testing.T) {
	manifest, ok := loadWithOverrides(t, t.TempDir()).Get("qaic")
	require.True(t, ok)

	assert.Equal(t, advertisedModelsAvailable, manifest.AdvertisedModels)
	assert.Equal(t, "--model", modelLaunchFlag(manifest))
	assert.True(t, manifest.Actions["unload_model"].StopEngine)
	if list := manifest.Actions["list_models"]; assert.NotNil(t, list.Result) {
		assert.True(t, list.Result.Lines)
	}
	plat, ok := manifest.HostPlatform()
	require.True(t, ok)
	assert.True(t, plat.Runtime.WaitForModel)
	assert.Empty(t, plat.Runtime.Args, "the model comes from the saved launch text")

	qaic, ok := engines.ByName(engines.NameQaic)
	require.True(t, ok)
	assert.True(t, qaic.LoadOnRequest)
}

// The launcher reads the model from --model, as launch_model writes it, and
// refuses anything else before it touches Docker.
func TestQaicLauncher_ReadsTheModelFlag(t *testing.T) {
	run := func(args ...string) string {
		cmd := exec.Command("sh", append([]string{"launchers/qaic-serve.sh"}, args...)...)
		cmd.Env = append(os.Environ(), "QAIC_HOST=127.0.0.1", "QAIC_PORT=1", "QAIC_MODELS_DIR="+t.TempDir())
		out, err := cmd.CombinedOutput()
		require.Error(t, err, "the launcher must fail without a QPC")
		return string(out)
	}

	assert.Contains(t, run("--model", "Qwen/Qwen3-30B-A3B"), "no QPC for Qwen/Qwen3-30B-A3B")
	assert.Contains(t, run("--model=Qwen/Qwen3-30B-A3B"), "no QPC for Qwen/Qwen3-30B-A3B")
	assert.Contains(t, run(), "no model")
	assert.Contains(t, run("Qwen/Qwen3-30B-A3B"), "unknown argument")
}

// A request for a Qualcomm model passes the one-model admission, and is
// refused only because the engine is disabled on this test host.
func TestQaic_AdmitsRequestTriggeredLoading(t *testing.T) {
	e := NewExecutor(loadWithOverrides(t, t.TempDir()), NewReporter(nil), func(string, any) {}, t.TempDir())

	_, err := e.prepareRequestedModel(t.Context(), "qaic", "Qwen/Qwen3-30B-A3B")

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "does not support request-triggered model loading")
	assert.ErrorIs(t, err, errRequestEngineDisabled)
}
