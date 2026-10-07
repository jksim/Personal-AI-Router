// SPDX-FileCopyrightText: Copyright (c) 2026 Jarrett Simerson
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"nvpair-shared/engines"
)

// MAX serves one model per process, like vLLM, so it uses the same model
// actions: a switch through a launch argument, Eject by stopping, and the
// shared Hugging Face cache for listing, download and delete.
func TestBundledMAXManifest_UsesTheOneModelActions(t *testing.T) {
	manifest, ok := loadWithOverrides(t, t.TempDir()).Get("max")
	require.True(t, ok, "max manifest not loaded")

	assert.Equal(t, advertisedModelsAvailable, manifest.AdvertisedModels, "enabled MAX must offer cached models for request-triggered loading")
	assert.Equal(t, "--model", modelLaunchFlag(manifest))
	assert.True(t, manifest.Actions["unload_model"].StopEngine, "unload_model must stop the engine")
	if list := manifest.Actions["list_models"]; assert.NotNil(t, list.HFCache) {
		assert.Equal(t, "{hf_hub_cache}", list.HFCache.Dir)
	}
	if del := manifest.Actions["delete_model"]; assert.NotNil(t, del.HFCache) {
		assert.True(t, del.HFCache.Delete)
	}
	if pull := manifest.Actions["pull_model"]; assert.NotNil(t, pull.HFPull) {
		assert.Equal(t, "hf", pull.HFPull.Tool)
	}

	plat, ok := manifest.HostPlatform()
	require.True(t, ok)
	assert.True(t, plat.Runtime.WaitForModel, "MAX waits for a model choice instead of starting on a default")
	assert.Equal(t, 8201, plat.Runtime.Port, "MAX's backend port moved off vLLM's 8001")
	assert.NotContains(t, plat.Runtime.Args, "--model", "the model comes from the saved launch text")

	max, ok := engines.ByName(engines.NameMax)
	require.True(t, ok)
	assert.True(t, max.LoadOnRequest)
	assert.Equal(t, 8200, max.FacadePort)
}

// A switch through MAX's own launch flag restarts the engine on the model.
func TestBundledMAXFlag_SwitchesAndRestartsTheEngine(t *testing.T) {
	manifest, ok := loadWithOverrides(t, t.TempDir()).Get("max")
	require.True(t, ok)
	e := switchModelExecutor(t, modelLaunchFlag(manifest))
	gen := startGeneration(t, e)

	_, err := loadModel(t, e, "HuggingFaceTB/SmolLM2-135M-Instruct")

	require.NoError(t, err)
	assert.Contains(t, launchTextOf(t, e), "--model HuggingFaceTB/SmolLM2-135M-Instruct")
	assert.True(t, mustStatus(t, e).Running)
	assert.NotEqual(t, gen, startGeneration(t, e), "the engine was restarted")
}

// A request for a MAX model passes the admission that only one-model engines
// pass, and is refused only because this test host has MAX disabled.
func TestBundledMAX_AdmitsRequestTriggeredLoading(t *testing.T) {
	e := NewExecutor(loadWithOverrides(t, t.TempDir()), NewReporter(nil), func(string, any) {}, t.TempDir())

	_, err := e.prepareRequestedModel(t.Context(), "max", "HuggingFaceTB/SmolLM2-135M-Instruct")

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "does not support request-triggered model loading")
	assert.ErrorIs(t, err, errRequestEngineDisabled)
}
