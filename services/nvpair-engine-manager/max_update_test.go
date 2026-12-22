// SPDX-FileCopyrightText: Copyright (c) 2026 Jarrett Simerson
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"nvpair-shared/engines"
	"nvpair-shared/pythontest"
)

const maxTestTag = "cp312-cp312-manylinux_2_34_x86_64"

// maxIndex answers PyPI's MAX metadata with one release.
func maxIndex(version, wheel string, yanked bool) string {
	return fmt.Sprintf(`{"info":{"version":%q},"urls":[{"filename":%q,"yanked":%t}]}`, version, wheel, yanked)
}

func serveMaxIndex(e *Executor, index string) {
	e.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "https://pypi.org/pypi/max/json":
			return releaseAPIResponse(http.StatusOK, nil, index)
		case "https://example.test/uv":
			return releaseAPIResponse(http.StatusOK, nil, "test bootstrap")
		case "http://127.0.0.1:8201/version":
			return releaseAPIResponse(http.StatusOK, nil, `{"version":"26.5.0"}`)
		}
		if req.URL.Hostname() == "127.0.0.1" {
			return http.DefaultTransport.RoundTrip(req)
		}
		return nil, fmt.Errorf("unexpected request %s", req.URL)
	})
}

type maxUpdateFixture struct {
	ex      *Executor
	st      *engineState
	control string // Names what fails in the next install: "build", "version", "start", or a test-request failure of the fake engine.
	weights string
}

func (f maxUpdateFixture) version(t *testing.T) string {
	t.Helper()
	installed, err := installedMax(t.Context(), filepath.Join(f.st.installDir, "venv", "bin", filepath.Base(fakeEngineBin)))
	require.NoError(t, err)
	return installed.Version
}

// newMaxUpdateFixture installs MAX 26.5.0 as package metadata in a real, empty
// venv. The fake server stands in for the max command, so no wheel is needed.
func newMaxUpdateFixture(t *testing.T) maxUpdateFixture {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("PAIR installs MAX on Linux")
	}
	python := pythontest.Python3(t)
	const build = `import pathlib, shutil, sys, venv
server, control, root, version = sys.argv[1:5]
fail = pathlib.Path(control).read_text()
env = pathlib.Path(root) / "venv"
venv.EnvBuilder(with_pip=False, symlinks=True).create(env)
if fail == "build":
    sys.exit("no space left on device")
command = env / "bin" / pathlib.Path(server).name
if fail == "start":
    command.write_text("#!/bin/sh\nexit 1\n")
    command.chmod(0o755)
else:
    shutil.copy2(server, command)
    (command.parent / "test-request").write_text(fail)
site = env / ("lib/python%d.%d" % sys.version_info[:2]) / "site-packages"
(site / "packaging").mkdir()
(site / "packaging" / "tags.py").write_text("def sys_tags(): return ['cp312-cp312-manylinux_2_34_x86_64']")
found = "26.6.0" if fail == "version" else version
dist = site / ("max-" + found + ".dist-info")
dist.mkdir()
(dist / "METADATA").write_text("Metadata-Version: 2.1\nName: max\nVersion: " + found + "\n")`
	control := filepath.Join(t.TempDir(), "fail")
	require.NoError(t, os.WriteFile(control, nil, 0o600))
	engine := testEngineManifest(filepath.Join("{install_dir}", "venv", "bin", filepath.Base(fakeEngineBin)))
	engine.Engine, engine.DisplayName = engines.NameMax, "MAX"
	engine.Actions["loaded_models"] = Action{
		HTTP:   &ActionHTTP{Method: "GET", Path: "/v1/models"},
		Result: &ActionResult{Array: "data", Field: "id"},
	}
	key := runtime.GOOS + "/" + runtime.GOARCH
	platform := engine.Platforms[key]
	platform.ModelsDir = t.TempDir()
	t.Setenv("HF_HOME", platform.ModelsDir)
	platform.Install = &Install{
		Fetch: &Fetch{URL: "https://example.test/uv", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("test bootstrap")))},
		Run:   []string{python, "-I", "-c", build, fakeEngineBin, control, "{install_dir}", "26.5.0"},
	}
	engine.Platforms[key] = platform
	ex := newTestExecutor(t, engine)
	raw, err := json.Marshal(engine)
	require.NoError(t, err)
	ex.reg.bundledRaw[engines.NameMax] = raw
	st, err := ex.state(engines.NameMax)
	require.NoError(t, err)
	out, err := exec.CommandContext(t.Context(), python, "-I", "-c", build, fakeEngineBin, control, st.installDir, "26.5.0").CombinedOutput()
	require.NoError(t, err, string(out))
	require.NoError(t, writeInstallMarker(st.installDir, engines.NameMax))
	weights := filepath.Join(platform.ModelsDir, "weights")
	require.NoError(t, os.WriteFile(weights, []byte("model data"), 0o600))
	serveMaxIndex(ex, maxIndex("26.8.0", "max-26.8.0-"+maxTestTag+".whl", false))
	t.Cleanup(ex.StopAll)
	return maxUpdateFixture{ex: ex, st: st, control: control, weights: weights}
}

func TestCheckMaxUpdate_OffersOnlyANewerStableReleaseForThisHost(t *testing.T) {
	f := newMaxUpdateFixture(t)
	check := func(name, version, wheelTag string, yanked bool, offered bool) {
		t.Run(name, func(t *testing.T) {
			serveMaxIndex(f.ex, maxIndex(version, "max-"+version+"-"+wheelTag+".whl", yanked))

			offer, err := f.ex.CheckEngineUpdate(t.Context(), engines.NameMax)

			require.NoError(t, err)
			if !offered {
				assert.Nil(t, offer)
				return
			}
			assert.Equal(t, &EngineUpdateInfo{
				CurrentVersion: "26.5.0", LatestVersion: version, InstallType: "managed",
				ReleaseURL: "https://pypi.org/project/max/" + version + "/",
			}, offer)
		})
	}
	check("newer release", "26.8.0", maxTestTag, false, true)
	check("newer release that sorts lower as text", "26.10.0", maxTestTag, false, true)
	check("installed release", "26.5.0", maxTestTag, false, false)
	check("older release", "26.4.0", maxTestTag, false, false)
	check("development build", "26.9.0.dev2026122106", maxTestTag, false, false)
	check("release candidate", "26.9.0rc1", maxTestTag, false, false)
	check("yanked release", "26.8.0", maxTestTag, true, false)
	check("no wheel for this Python", "26.8.0", "cp313-cp313-manylinux_2_34_x86_64", false, false)
	check("no wheel for this glibc", "26.8.0", "cp312-cp312-manylinux_2_39_x86_64", false, false)
}

func TestCheckMaxUpdate_ReportsAFailedIndexRequest(t *testing.T) {
	f := newMaxUpdateFixture(t)
	f.ex.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return releaseAPIResponse(http.StatusServiceUnavailable, nil, "")
	})

	_, err := f.ex.CheckEngineUpdate(t.Context(), engines.NameMax)

	assert.ErrorContains(t, err, "check MAX releases")
}

func TestCheckMaxUpdate_PointsAnInstallPAIRDoesNotOwnAtModular(t *testing.T) {
	external := &EngineUpdateInfo{
		CurrentVersion: "26.5.0", LatestVersion: "26.8.0", InstallType: "external",
		ReleaseURL:  "https://pypi.org/project/max/26.8.0/",
		DownloadURL: maxInstallGuide,
	}
	t.Run("install without PAIR's marker", func(t *testing.T) {
		f := newMaxUpdateFixture(t)
		clearInstallMarker(f.st.installDir)

		offer, err := f.ex.CheckEngineUpdate(t.Context(), engines.NameMax)

		require.NoError(t, err)
		assert.Equal(t, external, offer)
		assert.ErrorContains(t, f.ex.UpdateEngine(t.Context(), engines.NameMax), "PAIR-managed")
		assert.Equal(t, "26.5.0", f.version(t))
	})
	t.Run("adopted server", func(t *testing.T) {
		ex := newTestExecutor(t, testEngineManifest(fakeEngineBin))
		serveMaxIndex(ex, maxIndex("26.8.0", "max-26.8.0-"+maxTestTag+".whl", false))

		offer, err := ex.checkMaxRelease(t.Context(), nil, engineUpdateSnapshot{running: true, adopted: true, port: 8201})

		require.NoError(t, err)
		assert.Equal(t, external, offer)
	})
}

func TestUpdateMax_InstallsTheOfferedReleaseAndRestartsMAX(t *testing.T) {
	f := newMaxUpdateFixture(t)
	require.NoError(t, f.ex.Start(t.Context(), engines.NameMax))

	require.NoError(t, f.ex.UpdateEngine(t.Context(), engines.NameMax))

	assert.Equal(t, "26.8.0", f.version(t))
	status, err := f.ex.Status(engines.NameMax)
	require.NoError(t, err)
	assert.True(t, status.Running, "MAX runs again after the update")
	assert.True(t, installedByPAIR(f.st.installDir), "PAIR still owns the install")
	assert.NoDirExists(t, f.st.installDir+".update-backup")
	model, err := os.ReadFile(f.weights)
	require.NoError(t, err)
	assert.Equal(t, "model data", string(model))
}

func TestUpdateMax_LeavesAStoppedEngineStopped(t *testing.T) {
	f := newMaxUpdateFixture(t)

	require.NoError(t, f.ex.UpdateEngine(t.Context(), engines.NameMax))

	assert.Equal(t, "26.8.0", f.version(t))
	status, err := f.ex.Status(engines.NameMax)
	require.NoError(t, err)
	assert.False(t, status.Running)
}

func TestUpdateMax_RestoresAndRestartsTheOldReleaseAfterAFailure(t *testing.T) {
	for step, message := range map[string]string{
		"build":   "no space left on device",
		"version": "does not match",
		"start":   "",
	} {
		t.Run("failed "+step, func(t *testing.T) {
			f := newMaxUpdateFixture(t)
			require.NoError(t, f.ex.Start(t.Context(), engines.NameMax))
			require.NoError(t, os.WriteFile(f.control, []byte(step), 0o600))

			err := f.ex.UpdateEngine(t.Context(), engines.NameMax)

			require.ErrorContains(t, err, message)
			assert.Equal(t, "26.5.0", f.version(t))
			assert.True(t, installedByPAIR(f.st.installDir), "PAIR still owns the install")
			assert.NoDirExists(t, f.st.installDir+".update-backup")
			status, err := f.ex.Status(engines.NameMax)
			require.NoError(t, err)
			assert.True(t, status.Running, "the old release runs again")
		})
	}
}

func TestUpdateMax_RestoresTheOldReleaseWhenTheNewOneCannotServe(t *testing.T) {
	for _, failure := range []string{"crash", "server error", "no answer"} {
		t.Run(failure, func(t *testing.T) {
			f := newMaxUpdateFixture(t)
			f.ex.testRequestTimeout = 2 * time.Second
			require.NoError(t, f.ex.Start(t.Context(), engines.NameMax))
			require.NoError(t, os.WriteFile(f.control, []byte(failure), 0o600))

			err := f.ex.UpdateEngine(t.Context(), engines.NameMax)

			require.ErrorContains(t, err, "MAX 26.8.0 started but failed a test request")
			assert.Equal(t, "26.5.0", f.version(t))
			assert.True(t, installedByPAIR(f.st.installDir), "PAIR still owns the install")
			assert.NoDirExists(t, f.st.installDir+".update-backup")
			status, err := f.ex.Status(engines.NameMax)
			require.NoError(t, err)
			require.True(t, status.Running, "the old release runs again")
			assert.NoError(t, f.ex.testMaxRequest(t.Context(), f.st), "the old release serves")
			image, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", f.st.proc.cmd.Process.Pid))
			require.NoError(t, err)
			assert.Equal(t, filepath.Join(f.st.installDir, "venv", "bin", filepath.Base(fakeEngineBin)), image, "the new release no longer runs")
		})
	}
}

func TestUpdateMax_KeepsAReleaseThatRefusesTheTestRequest(t *testing.T) {
	f := newMaxUpdateFixture(t)
	require.NoError(t, f.ex.Start(t.Context(), engines.NameMax))
	require.NoError(t, os.WriteFile(f.control, []byte("refusal"), 0o600))

	require.NoError(t, f.ex.UpdateEngine(t.Context(), engines.NameMax))

	assert.Equal(t, "26.8.0", f.version(t))
}

func TestUpdateMax_StopEndsTheTestRequest(t *testing.T) {
	f := newMaxUpdateFixture(t)
	require.NoError(t, f.ex.Start(t.Context(), engines.NameMax))
	require.NoError(t, os.WriteFile(f.control, []byte("no answer"), 0o600))
	updated := make(chan error, 1)
	go func() { updated <- f.ex.UpdateEngine(context.WithoutCancel(t.Context()), engines.NameMax) }()
	received := filepath.Join(f.st.installDir, "venv", "bin", "test-request-received")
	require.Eventually(t, func() bool { return fileExists(received) }, time.Minute, 10*time.Millisecond)

	began := time.Now()
	require.NoError(t, f.ex.Stop(engines.NameMax))

	assert.Less(t, time.Since(began), 30*time.Second, "Stop must not wait for the test request to time out")
	require.Error(t, <-updated)
	status, err := f.ex.Status(engines.NameMax)
	require.NoError(t, err)
	assert.False(t, status.Running)
	assert.Equal(t, "26.5.0", f.version(t))
}

func TestTestMaxRequest_FailsWhenMAXAlreadyStopped(t *testing.T) {
	f := newMaxUpdateFixture(t)

	assert.ErrorContains(t, f.ex.testMaxRequest(t.Context(), f.st), "MAX stopped")

	f.st.awaitingModel = true
	assert.NoError(t, f.ex.testMaxRequest(t.Context(), f.st), "MAX without a model has nothing to serve")
}

func TestMaxTestRequest_MatchesTheServedTask(t *testing.T) {
	for name, tc := range map[string]struct {
		args       []string
		path, body string
	}{
		"no task":    {nil, "/v1/completions", `{"model":"org/m","prompt":"Hello","max_tokens":8}`},
		"text":       {[]string{"--task", "text_generation"}, "/v1/completions", `{"model":"org/m","prompt":"Hello","max_tokens":8}`},
		"embeddings": {[]string{"--task=embeddings_generation"}, "/v1/embeddings", `{"model":"org/m","input":"Hello"}`},
		"images":     {[]string{"--task", "pixel_generation"}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			path, body := maxTestRequest(tc.args, "org/m")

			assert.Equal(t, tc.path, path)
			if tc.body == "" {
				assert.Nil(t, body)
				return
			}
			raw, err := json.Marshal(body)
			require.NoError(t, err)
			assert.JSONEq(t, tc.body, string(raw))
		})
	}
}

// interruptMaxUpdate leaves the files as they are when PAIR dies during a build.
func interruptMaxUpdate(t *testing.T, f maxUpdateFixture) {
	t.Helper()
	marker, err := readEngineInstallMarker(f.st.installDir, engines.NameMax)
	require.NoError(t, err)
	require.NoError(t, os.Rename(f.st.installDir, f.st.installDir+".update-backup"))
	require.NoError(t, os.Mkdir(f.st.installDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(f.st.installDir, venvPendingMarker), marker, 0o600))
}

func TestUpdateMax_RestoresAnInterruptedUpdateWhenPAIRStarts(t *testing.T) {
	f := newMaxUpdateFixture(t)
	interruptMaxUpdate(t, f)

	next := restartUpdateFixture(t, f.ex)
	_, err := next.state(engines.NameMax)

	require.NoError(t, err)
	assert.Equal(t, "26.5.0", f.version(t))
	assert.NoDirExists(t, f.st.installDir+".update-backup")
}

func TestUninstallMax_RemovesTheUpdateBackup(t *testing.T) {
	f := newMaxUpdateFixture(t)
	backup := f.st.installDir + ".update-backup"
	require.NoError(t, writeInstallMarker(backup, engines.NameMax))
	f.st.plat.Uninstall = &Uninstall{Remove: []string{"{install_dir}"}}

	require.NoError(t, f.ex.Uninstall(t.Context(), engines.NameMax))

	assert.NoDirExists(t, backup)
	assert.NoDirExists(t, f.st.installDir)
}

// The updater replaces the last installer argument, so the bundled recipe must
// take its version from there and nowhere else.
func TestBundledMaxInstaller_TakesItsVersionFromTheLastArgument(t *testing.T) {
	manifest, ok := loadWithOverrides(t, t.TempDir()).Get(engines.NameMax)
	require.True(t, ok)
	run := manifest.Platforms["linux/amd64"].Install.Run

	require.GreaterOrEqual(t, len(run), 6)
	assert.Equal(t, []string{"{download}", "{install_dir}", "26.5.0"}, run[len(run)-3:])
	assert.Contains(t, run[2], `"max[serve]==$3"`)
	assert.NotContains(t, run[2], "26.5.0")
}
