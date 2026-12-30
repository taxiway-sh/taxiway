//go:build e2e

package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/modelcatalog"
	"github.com/taxiway-sh/taxiway/internal/phases"
	"github.com/taxiway-sh/taxiway/internal/recording"
)

const e2eFixtureRepoURL = "https://github.com/taxiway-sh/e2e-fixture.git"
const e2eFakeModelResponse = "taxiway e2e fake upstream"

// Orchestrators own workspace layout and session behavior. Agent assertions are
// selected separately from the agents declared in the orchestrator manifest.
type e2eOrchestratorExpectations struct {
	model                       string
	recordInput                 string
	workspaceAssertion          string
	workspace                   func(*testing.T) e2eFixtureWorkspace
	workspaceTrustedBeforeStart bool
	assertSessions              func(*testing.T, *RootState, string)
	checkHandoff                func(*testing.T, *RootState, string)
	// readinessActions replaces the single-session readiness probe and the
	// interactive shell step for orchestrators that run several native agent sessions.
	readinessActions func(*testing.T, *RootState, string, string)
	// upSettings are explicit, non-default selections proven by the up scenario.
	upSettings []string
	// settingsFile means Claude reads its bypass-warning setting from a
	// --settings file written by the orchestrator instead of inline JSON.
	settingsFile bool
	// resetStopLabel is the step the adapter's stop.sh hook plans before reset
	// clears the workspace; empty when the adapter has no stop hook.
	resetStopLabel string
	// assertRestarted observes the sessions after a lab was stopped and started again.
	assertRestarted func(*testing.T, *RootState, string)
	// assertServicesRunning observes, before reset, what assertServicesStopped looks for.
	assertServicesRunning func(*testing.T, *RootState, string)
	// assertServicesStopped observes that reset stopped the adapter's services.
	assertServicesStopped func(*testing.T, *RootState, string)
}

type e2eFixtureWorkspace struct {
	checkCommand string
	description  string
	repository   string
}

func e2eExpectations(t *testing.T, orch string) e2eOrchestratorExpectations {
	t.Helper()
	switch orch {
	case "claude-code":
		return e2eOrchestratorExpectations{
			model: e2ePrincipalModel(t, orch), recordInput: "/status",
			workspaceAssertion: "assert:workspace-cloned", workspace: e2ePlainFixtureWorkspace,
			workspaceTrustedBeforeStart: true,
			assertSessions:              assertE2EClaudeCodeSession,
			resetStopLabel:              "Stopping the Claude Code session and background sessions when present",
			assertServicesRunning:       assertE2EProcessInWorkspace,
			assertServicesStopped:       assertE2ENoProcessInDeletedDirectory,
		}
	case "codex":
		return e2eOrchestratorExpectations{
			model: e2ePrincipalModel(t, orch), recordInput: "/status",
			workspaceAssertion: "assert:workspace-cloned", workspace: e2ePlainFixtureWorkspace,
			workspaceTrustedBeforeStart: true,
			resetStopLabel:              "Stopping the Codex session and background server when present",
			assertServicesRunning:       assertE2ECodexServerRunning,
			assertServicesStopped:       assertE2ENoProcessInDeletedDirectory,
		}
	case "gastown":
		return e2eOrchestratorExpectations{
			model: e2ePrincipalModel(t, orch), recordInput: "gt status",
			workspaceAssertion: "assert:workspace-provisioned", workspace: e2eGastownFixtureWorkspace,
			// Gastown approves each working directory when its agent launches.
			workspaceTrustedBeforeStart: false, assertSessions: assertE2EGastownSessions,
			checkHandoff: runE2EGastownHandoff, readinessActions: runE2EGastownReadinessActions,
			resetStopLabel:        "Stopping Gas Town services when present",
			assertServicesRunning: assertE2EGastownServicesRunning,
			assertServicesStopped: assertE2EGastownStopped,
		}
	case "gascity":
		return e2eOrchestratorExpectations{
			model: e2ePrincipalModel(t, orch), recordInput: "gc status",
			workspaceAssertion: "assert:workspace-provisioned", workspace: e2eGascityFixtureWorkspace,
			// The workspace clone is trusted before start; start trusts the city.
			workspaceTrustedBeforeStart: true, assertSessions: assertE2EGascitySessions,
			checkHandoff: runE2EGascityHandoff, readinessActions: runE2EGascityReadinessActions,
			upSettings: []string{"effort=high"}, settingsFile: true,
			resetStopLabel:        "Stopping the Gas City session, city, supervisor and nudge pollers when present",
			assertServicesRunning: assertE2EGascityRunning,
			assertServicesStopped: assertE2EGascityStopped,
			assertRestarted:       assertE2EGascityNoAgentHeld,
		}
	default:
		t.Fatalf("unsupported E2E orchestrator %q", orch)
		return e2eOrchestratorExpectations{}
	}
}

func TestE2E_OrchestratorCodex_Up(t *testing.T) {
	testE2EOrchestratorUp(t, "codex")
}

func TestE2E_OrchestratorClaudeCode_Up(t *testing.T) {
	testE2EOrchestratorUp(t, "claude-code")
}

func TestE2E_OrchestratorGastown_Up(t *testing.T) {
	testE2EOrchestratorUp(t, "gastown")
}

func TestE2E_OrchestratorGascity_Up(t *testing.T) {
	testE2EOrchestratorUp(t, "gascity")
}

func TestE2E_OrchestratorCodex_PrepareRun(t *testing.T) {
	testE2EOrchestratorPrepareRun(t, "codex")
}

func TestE2E_OrchestratorClaudeCode_PrepareRun(t *testing.T) {
	testE2EOrchestratorPrepareRun(t, "claude-code")
}

func TestE2E_OrchestratorGastown_PrepareRun(t *testing.T) {
	testE2EOrchestratorPrepareRun(t, "gastown")
}

func TestE2E_OrchestratorGascity_PrepareRun(t *testing.T) {
	testE2EOrchestratorPrepareRun(t, "gascity")
}

func TestE2E_OrchestratorCodex_PhaseByPhase(t *testing.T) {
	testE2EOrchestratorPhaseByPhase(t, "codex")
}

func TestE2E_OrchestratorClaudeCode_PhaseByPhase(t *testing.T) {
	testE2EOrchestratorPhaseByPhase(t, "claude-code")
}

func TestE2E_OrchestratorGastown_PhaseByPhase(t *testing.T) {
	testE2EOrchestratorPhaseByPhase(t, "gastown")
}

func TestE2E_OrchestratorGascity_PhaseByPhase(t *testing.T) {
	testE2EOrchestratorPhaseByPhase(t, "gascity")
}

func testE2EOrchestratorPrepareRun(t *testing.T, orch string) {
	t.Helper()
	expectations := e2eExpectations(t, orch)
	requireDockerOrSkip(t)

	scope := e2eOrchestratorScope(orch, "prepare-run")
	configureE2EScenarioEnvironment(t, scope)
	id := uniqueDockerID(t, orch, "prepare-run")
	lab := labNameFromID(id)
	fakeUpstream := startE2EFakeModelUpstream(t)
	root, state, tb := buildRealOrchestratorDockerRoot(t, orch, scope)
	cleanupE2EOrchestratorLab(t, state, id, lab, orch)
	configureE2ELiteLLMModelCatalog(t, state, fakeUpstream.baseURL)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)

	runE2EStep(t, "taxiway:init", func(t *testing.T) {
		ensureE2ERuntimeInitialized(t, root, tb)
		runE2EAssert(t, "assert:runtime-initialized", func(t *testing.T) {
			assertE2EObservabilityRunning(t, state)
		})
	})

	runE2EStep(t, fmt.Sprintf("taxiway:prepare[--type=%s]", orch), func(t *testing.T) {
		runE2ECommand(t, root, tb, "prepare", lab, "--type", orch, "--set", "auth_mode=api-key", "--set", e2eHarnessPin(orch))
		configureE2EFixtureWorkspace(t, state, id)
		runE2EAssert(t, "assert:phase-verified", func(t *testing.T) {
			assertE2EPhase(t, stateDir, id, phases.PhaseVerify)
		})
		runE2EAssert(t, "assert:node-toolchain-ready", func(t *testing.T) {
			assertE2ENodeToolchain(t, state, id)
		})
		runE2EAssert(t, "assert:asciinema-version", func(t *testing.T) {
			assertE2EAsciinemaVersion(t, state, id)
		})
		runE2EAssert(t, "assert:lab-listed", func(t *testing.T) {
			assertE2EList(t, root, tb, lab, orch, "degraded", "verified")
		})
	})

	if orch != "codex" {
		// Claude asks its first-run questions at the start that follows; they are answered here.
		runE2EStep(t, "fixture:complete-native-onboarding", func(t *testing.T) {
			configureE2ECompletedClaudeOnboarding(t, state, id, orch)
		})
	}

	runE2EStep(t, "taxiway:run[--skip-auth-check]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "run", lab, "--skip-auth-check")
		runE2EAssert(t, "assert:phase-started", func(t *testing.T) {
			assertE2EPhase(t, stateDir, id, phases.PhaseStart)
		})
		runE2EAssert(t, "assert:lab-has-installed-scripts", func(t *testing.T) {
			assertE2ELabHasInstalledScripts(t, state, id)
		})
		runE2EAssert(t, "assert:docker-resources-labelled", func(t *testing.T) {
			assertE2EDockerResourcesLabelled(t, state)
		})
		runE2EAssert(t, "assert:lab-listed", func(t *testing.T) {
			assertE2EList(t, root, tb, lab, orch, "running", "started")
		})
		runE2EAssert(t, expectations.workspaceAssertion, func(t *testing.T) {
			assertE2EFixtureWorkspace(t, state, id, orch)
		})
		runE2EAssert(t, "assert:workspace-mirror-trusted", func(t *testing.T) {
			assertE2EWorkspaceMirrorTrusted(t, state, id)
		})
		runE2EAssert(t, "assert:gateway-started", func(t *testing.T) {
			assertE2EGatewayRuntimeRunning(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:gateway-models-priced", func(t *testing.T) {
			assertE2EGatewayModelsPriced(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:gateway-routed", func(t *testing.T) {
			assertE2EGatewayRequestRouted(t, state, lab, orch, fakeUpstream)
		})
		runE2EAssert(t, "assert:gateway-protocol-preserved", func(t *testing.T) {
			assertE2EGatewayProtocol(t, state, lab, orch, fakeUpstream)
		})
		runE2EAssert(t, "assert:trace-ingested", func(t *testing.T) {
			assertE2EObservabilityTraceIngested(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:generation-cost-provided", func(t *testing.T) {
			assertE2EGenerationCostProvided(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:shell-target-ready", func(t *testing.T) {
			assertE2EShellCheck(t, root, tb, lab, orch)
		})
		assertE2EStartedAgents(t, state, id, orch)

	})

	if expectations.readinessActions != nil {
		expectations.readinessActions(t, state, id, "after-start")
	} else {
		runE2EStep(t, "agent:send[controlled-readiness-probe]", func(t *testing.T) {
			observation := runE2EInteractiveProbe(t, state, id, "", orch)
			runE2EAssert(t, "assert:interactive-response-completed", func(t *testing.T) {
				assertE2EInteractiveObservation(t, observation, false)
			})
		})
	}

	runE2EStep(t, e2eCommandStepAt("after-start", "doctor"), func(t *testing.T) {
		runE2ECommand(t, root, tb, "doctor", lab)
	})

	runE2EStep(t, "taxiway:rm[--yes]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "rm", "--yes", lab)
		runE2EAssert(t, "assert:lab-removed", func(t *testing.T) {
			exists, err := state.Driver.Exists(context.Background(), id)
			require.NoError(t, err)
			require.False(t, exists)
		})
	})

	runE2EStep(t, "taxiway:destroy[--yes]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "destroy", "--yes")
		runE2EAssert(t, "assert:runtime-destroyed", func(t *testing.T) {
			assertE2ERuntimeDestroyed(t, state)
		})
	})
}

type e2eDryRunLabels struct {
	Bootstrap []string
	Install   []string
	Verify    []string
	Workspace []string
	Auth      []string
	Start     []string
}

func e2eSemanticDryRunLabels(orch string) e2eDryRunLabels {
	labels := e2eDryRunLabels{Bootstrap: []string{"Guest environment: container", "Updating apt cache", "Enabling Corepack"}}
	switch orch {
	case "codex":
		labels.Install = []string{"Installing @openai/codex@"}
		labels.Verify = []string{"Verifying codex version and help"}
		labels.Workspace = []string{"Cloning workspace repository"}
		labels.Auth = []string{"Authentication is managed by the Taxiway LiteLLM gateway"}
		labels.Start = []string{"Starting tmux session 'codex'"}
	case "claude-code":
		labels.Install = []string{"Installing @anthropic-ai/claude-code@"}
		labels.Verify = []string{"Verifying claude version, help, and auth status"}
		labels.Workspace = []string{"Cloning workspace repository"}
		labels.Auth = []string{"Checking Claude Code authentication"}
		labels.Start = []string{"Starting tmux session 'claude-code'"}
	case "gastown":
		labels.Install = []string{"Installing Gas Town", "Installing @anthropic-ai/claude-code@"}
		labels.Verify = []string{"Verifying tool versions", "Verifying claude version, help, and auth status"}
		labels.Workspace = []string{"Adding rig", "Adding crew workspace"}
		labels.Auth = []string{"Checking Claude Code authentication"}
		labels.Start = []string{"Checking Gas Town runtime health", "Starting crew workspace", "Starting tmux session 'gastown'"}
	case "gascity":
		labels.Install = []string{"Installing Gas City", "Installing @anthropic-ai/claude-code@"}
		labels.Verify = []string{"Verifying tool versions", "Verifying claude version, help, and auth status"}
		labels.Workspace = []string{"Cloning workspace repository", "Adding rig 'e2e-fixture'"}
		labels.Auth = []string{"Checking Claude Code authentication"}
		labels.Start = []string{"Configuring Gas City for the Taxiway LiteLLM gateway", "Waiting for Gas City agent sessions", "Starting tmux session 'gascity'"}
	}
	return labels
}

func testE2EOrchestratorPhaseByPhase(t *testing.T, orch string) {
	t.Helper()
	expectations := e2eExpectations(t, orch)
	requireDockerOrSkip(t)

	scope := e2eOrchestratorScope(orch, "phase-by-phase")
	configureE2EScenarioEnvironment(t, scope)
	id := uniqueDockerID(t, orch, "phase-by-phase")
	lab := labNameFromID(id)
	fakeUpstream := startE2EFakeModelUpstream(t)
	root, state, tb := buildRealOrchestratorDockerRoot(t, orch, scope)
	cleanupE2EOrchestratorLab(t, state, id, lab, orch)
	configureE2ELiteLLMModelCatalog(t, state, fakeUpstream.baseURL)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	dryRunLabels := e2eSemanticDryRunLabels(orch)

	runE2EStep(t, fmt.Sprintf("taxiway:create[--type=%s,--dry-run]", orch), func(t *testing.T) {
		existedBefore, err := state.Driver.Exists(context.Background(), id)
		require.NoError(t, err)
		phaseStateBefore := captureE2EPhaseState(stateDir, id)
		output := runE2EDryRunCommand(t, root, tb, state, false, "create", lab, "--type", orch)
		require.Contains(t, output, "Creating Docker lab runtime")
		require.Contains(t, output, "No changes were made.")
		runE2EAssert(t, "assert:phase-markers-preserved", func(t *testing.T) {
			require.Equal(t, phaseStateBefore, captureE2EPhaseState(stateDir, id))
		})
		runE2EAssert(t, "assert:lab-runtime-preserved", func(t *testing.T) {
			existsAfter, err := state.Driver.Exists(context.Background(), id)
			require.NoError(t, err)
			require.Equal(t, existedBefore, existsAfter)
		})
	})

	runE2EStep(t, fmt.Sprintf("taxiway:create[--type=%s]", orch), func(t *testing.T) {
		runE2ECommand(t, root, tb, "create", lab, "--type", orch)
		configureE2EFixtureWorkspace(t, state, id)
		runE2EAssert(t, "assert:phase-created", func(t *testing.T) {
			assertE2EPhase(t, stateDir, id, phases.PhaseCreate)
		})
		runE2EAssert(t, "assert:lab-listed", func(t *testing.T) {
			assertE2EList(t, root, tb, lab, orch, "degraded", "created")
		})
		runE2EAssert(t, "assert:container-guest-contract", func(t *testing.T) {
			assertE2EContainerGuest(t, state, id)
		})
		runE2EAssert(t, "assert:driver-inspection-errors-preserved", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := state.Driver.Exists(ctx, id)
			require.ErrorIs(t, err, context.Canceled, "inspection failure must not mean absent")
			st, err := state.Driver.Status(ctx, id)
			require.ErrorIs(t, err, context.Canceled)
			require.Empty(t, st.State)
		})
	})

	// Docker's own pause, which no Taxiway command does: Taxiway must report it as it is.
	runE2EStep(t, "docker:pause[owned-lab-inspection-fixture]", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", "pause", id).CombinedOutput()
		require.NoError(t, err, "pause owned lab: %s", out)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, "docker", "unpause", id).CombinedOutput()
			require.NoError(t, err, "resume owned lab: %s", out)
		})
		runE2EAssert(t, "assert:paused-lab-reported-paused", func(t *testing.T) {
			st, err := state.Driver.Status(context.Background(), id)
			require.NoError(t, err)
			require.Equal(t, "paused", st.State, "a paused lab must not be reported as stopped")
			require.Contains(t, runE2ECommand(t, root, tb, "list", lab), "paused")
		})
	})

	runE2EScriptDryRunStep(t, "taxiway:bootstrap[--dry-run]", root, tb, state, stateDir, id, false, dryRunLabels.Bootstrap, "bootstrap", lab)
	runE2EStep(t, "taxiway:bootstrap", func(t *testing.T) {
		// Unlike prepare and up, bootstrap prints to a buffer that the test must show.
		t.Logf("bootstrap output:\n%s", runE2ECommand(t, root, tb, "bootstrap", lab))
		runE2EAssert(t, "assert:phase-bootstrapped", func(t *testing.T) {
			assertE2EPhase(t, stateDir, id, phases.PhaseBootstrap)
		})
		runE2EAssert(t, "assert:node-toolchain-ready", func(t *testing.T) {
			assertE2ENodeToolchain(t, state, id)
		})
		runE2EAssert(t, "assert:asciinema-version", func(t *testing.T) {
			assertE2EAsciinemaVersion(t, state, id)
		})
	})

	runE2EScriptDryRunStep(t, "taxiway:install[--dry-run]", root, tb, state, stateDir, id, false, dryRunLabels.Install, "install", lab)
	runE2EStep(t, "taxiway:install", func(t *testing.T) {
		runE2ECommand(t, root, tb, "install", lab, "--set", "model="+expectations.model, "--set", e2eHarnessPin(orch))
		runE2EAssert(t, "assert:phase-installed", func(t *testing.T) {
			assertE2EPhase(t, stateDir, id, phases.PhaseInstall)
		})
		runE2EAssert(t, "assert:lab-work-trusted", func(t *testing.T) {
			assertE2EAgentsWorkspaceTrusted(t, state, id, orch, LabWorkRoot)
		})
	})

	runE2EScriptDryRunStep(t, "taxiway:verify[--dry-run]", root, tb, state, stateDir, id, false, dryRunLabels.Verify, "verify", lab)
	runE2EStep(t, "taxiway:verify", func(t *testing.T) {
		runE2ECommand(t, root, tb, "verify", lab)
		runE2EAssert(t, "assert:phase-verified", func(t *testing.T) {
			assertE2EPhase(t, stateDir, id, phases.PhaseVerify)
		})
	})

	runE2EStep(t, "taxiway:gateway[--dry-run]", func(t *testing.T) {
		phaseStateBefore := captureE2EPhaseState(stateDir, id)
		ref := config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()}
		sidecar := e2eLabLiteLLMContainer(state, ref)
		sidecarStateBefore := e2eDockerContainerState(t, sidecar)
		output := runE2EDryRunCommand(t, root, tb, state, false, "gateway", lab)
		require.Contains(t, output, "Configuring lab gateway environment")
		require.Contains(t, output, "Reconciling LiteLLM sidecar")
		runE2EAssert(t, "assert:phase-markers-preserved", func(t *testing.T) {
			require.Equal(t, phaseStateBefore, captureE2EPhaseState(stateDir, id))
		})
		runE2EAssert(t, "assert:gateway-runtime-preserved", func(t *testing.T) {
			require.Equal(t, sidecarStateBefore, e2eDockerContainerState(t, sidecar))
		})
	})

	runE2EStep(t, "taxiway:gateway", func(t *testing.T) {
		runE2ECommand(t, root, tb, "gateway", lab)
		runE2EAssert(t, "assert:phase-gateway-completed", func(t *testing.T) {
			assertE2EPhase(t, stateDir, id, phases.PhaseGateway)
		})
		runE2EAssert(t, "assert:gateway-started", func(t *testing.T) {
			assertE2EGatewayRuntimeRunning(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:gateway-models-priced", func(t *testing.T) {
			assertE2EGatewayModelsPriced(t, state, lab, orch)
		})
	})

	// LiteLLM reads its model list only when it starts, and a restart can cut the
	// responses in progress: for another model list, only a command that asks for it may.
	ref := config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()}
	var addedModel, gatewayBefore, gatewayApplied string
	var restoreCatalog func(*testing.T)
	runE2EStep(t, "fixture:add-active-model-to-catalog", func(fixtureT *testing.T) {
		addedModel, restoreCatalog = addE2ECatalogModel(fixtureT, state, orch, "active")
		restore := restoreCatalog
		t.Cleanup(func() { restore(t) })
		gatewayBefore = e2eGatewayGeneration(fixtureT, state, ref)
	})
	runE2EStep(t, e2eCommandStepAt("changed-catalog", "create"), func(t *testing.T) {
		shown := e2eStderrOf(t, func() { runE2ECommand(t, root, tb, "create", lab, "--type", orch) })
		runE2EAssert(t, "assert:running-gateway-left-alone", func(t *testing.T) {
			assertE2EGatewayLeftAlone(t, state, ref, shown, gatewayBefore, addedModel)
		})
	})
	runE2EStep(t, e2eCommandStepAt("changed-catalog", "gateway"), func(t *testing.T) {
		database := strings.TrimSuffix(e2eLabLiteLLMContainer(state, ref), "-litellm-1") + "-postgres-1"
		databaseBefore := e2eContainerGeneration(t, database)
		shown := e2eStderrOf(t, func() { runE2ECommand(t, root, tb, "gateway", lab) })
		gatewayApplied = e2eGatewayGeneration(t, state, ref)
		runE2EAssert(t, "assert:changed-models-served", func(t *testing.T) {
			require.Contains(t, shown, "Restarting the gateway of lab")
			require.NotEqual(t, gatewayBefore, gatewayApplied, "gateway must restart a gateway whose configuration changed")
			require.Equal(t, databaseBefore, e2eContainerGeneration(t, database), "the gateway's database must keep running")
			require.Contains(t, e2eServedModelNames(t, state, ref), addedModel)
		})
	})
	runE2EStep(t, e2eCommandStepAt("unchanged-catalog", "gateway"), func(t *testing.T) {
		shown := e2eStderrOf(t, func() { runE2ECommand(t, root, tb, "gateway", lab) })
		runE2EAssert(t, "assert:unchanged-gateway-not-restarted", func(t *testing.T) {
			require.NotContains(t, shown, "Restarting the gateway of lab")
			require.Equal(t, gatewayApplied, e2eGatewayGeneration(t, state, ref))
		})
	})
	// The next commands use the catalog of the scenario. The gateway still serves the added model.
	runE2EStep(t, "fixture:restore-catalog", func(t *testing.T) { restoreCatalog(t) })

	// Exercise late observability startup with the real gateway created above.
	// No fixture edits its keys or Compose configuration.
	runE2EStep(t, e2eCommandStepAt("after-gateway", "init"), func(t *testing.T) {
		before := e2eGatewayGeneration(t, state, ref)
		output := runE2ECommand(t, root, tb, "init")
		runE2EAssert(t, "assert:untraced-gateway-warning", func(t *testing.T) {
			require.Contains(t, output, fmt.Sprintf("lab %q gateway is not configured to send Langfuse traces", lab))
			require.Contains(t, output, "taxiway --state-dir "+shellQuote(state.Flags.StateDir)+" gateway -- '"+lab+"'")
		})
		runE2EAssert(t, "assert:runtime-initialized", func(t *testing.T) {
			assertE2EObservabilityRunning(t, state)
		})
		runE2EAssert(t, "assert:gateway-runtime-preserved", func(t *testing.T) {
			assertE2EGatewayRuntimeRunning(t, state, lab, orch)
			require.Equal(t, before, e2eGatewayGeneration(t, state, ref), "init must neither replace nor restart the gateway")
			values, err := readLabGatewayEnv(stateDir, ref)
			require.NoError(t, err)
			require.Empty(t, values[labLangfuseProjectPublicKeyEnv], "startup must not silently reconcile the gateway")
		})
	})

	runE2EStep(t, e2eCommandStepAt("after-init", "status"), func(t *testing.T) {
		output := runE2ECommand(t, root, tb, "status")
		runE2EAssert(t, "assert:proxy-answers", func(t *testing.T) {
			require.Contains(t, output, "Proxy:\n  Status: running\n")
		})
	})

	runE2EStep(t, "taxiway:gateway[enable-tracing]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "gateway", lab)
		runE2EAssert(t, "assert:tracing-configured", func(t *testing.T) {
			values, err := readLabGatewayEnv(stateDir, ref)
			require.NoError(t, err)
			require.NotEmpty(t, values[labLangfuseProjectPublicKeyEnv])
			require.NotEmpty(t, values[labLangfuseProjectSecretKeyEnv])
			assertE2EGatewayRuntimeRunning(t, state, lab, orch)
		})
	})

	runE2EScriptDryRunStep(t, "taxiway:workspace[--dry-run]", root, tb, state, stateDir, id, false, dryRunLabels.Workspace, "workspace", lab)
	runE2EStep(t, "taxiway:workspace", func(t *testing.T) {
		runE2ECommand(t, root, tb, "workspace", lab)
		runE2EAssert(t, "assert:phase-workspace-created", func(t *testing.T) {
			assertE2EPhase(t, stateDir, id, phases.PhaseWorkspace)
		})
		runE2EAssert(t, expectations.workspaceAssertion, func(t *testing.T) {
			assertE2EFixtureWorkspace(t, state, id, orch)
		})
		if expectations.workspaceTrustedBeforeStart {
			runE2EAssert(t, "assert:repository-trusted", func(t *testing.T) {
				assertE2EAgentsWorkspaceTrusted(t, state, id, orch, expectations.workspace(t).repository)
			})
		}
		runE2EAssert(t, "assert:workspace-mirror-trusted", func(t *testing.T) {
			assertE2EWorkspaceMirrorTrusted(t, state, id)
		})
	})

	// Before start, so that the refresh meets no work of an agent.
	runE2EStep(t, "fixture:leave-a-hook-in-the-mirror-and-refresh", func(t *testing.T) {
		hostMarker, labMarker := refreshE2EMirrorWithHook(t, state, id)
		runE2EAssert(t, "assert:only-the-lab-runs-the-mirror's-hook", func(t *testing.T) {
			require.NoFileExists(t, hostMarker)
			require.True(t, labMarker, "the lab's own Git must have run the hook")
		})
	})
	// Stands for an agent that pushes its work: the lab's own Git pushes a branch.
	runE2EStep(t, "fixture:push-a-branch-to-the-mirror", func(t *testing.T) {
		pushE2EMirrorBranch(t, state, id, "taxiway-e2e-result")
		runE2EAssert(t, "assert:host-can-fetch-what-the-lab-pushed", func(t *testing.T) {
			assertE2EMirrorBranchReadable(t, state, id, "taxiway-e2e-result")
		})
	})

	runE2EScriptDryRunStep(t, "taxiway:auth[--dry-run]", root, tb, state, stateDir, id, false, dryRunLabels.Auth, "auth", lab)
	runE2EStep(t, "taxiway:auth", func(t *testing.T) {
		runE2ECommand(t, root, tb, "auth", lab, "--set", "auth_mode=api-key")
		runE2EAssert(t, "assert:phase-authenticated", func(t *testing.T) {
			assertE2EPhase(t, stateDir, id, phases.PhaseAuth)
		})
	})

	if orch != "codex" {
		// Claude asks its first-run questions at the start that follows; they are answered here.
		runE2EStep(t, "fixture:complete-native-onboarding", func(t *testing.T) {
			configureE2ECompletedClaudeOnboarding(t, state, id, orch)
		})
	}

	runE2EScriptDryRunStep(t, "taxiway:start[--dry-run]", root, tb, state, stateDir, id, false, dryRunLabels.Start, "start", lab)
	runE2EStep(t, "taxiway:start", func(t *testing.T) {
		runE2ECommand(t, root, tb, "start", lab)
		runE2EAssert(t, "assert:phase-started", func(t *testing.T) {
			assertE2EPhase(t, stateDir, id, phases.PhaseStart)
		})
		runE2EAssert(t, "assert:lab-has-installed-scripts", func(t *testing.T) {
			assertE2ELabHasInstalledScripts(t, state, id)
		})
		runE2EAssert(t, "assert:docker-resources-labelled", func(t *testing.T) {
			assertE2EDockerResourcesLabelled(t, state)
		})
		runE2EAssert(t, "assert:lab-listed", func(t *testing.T) {
			assertE2EList(t, root, tb, lab, orch, "running", "started")
		})
		runE2EAssert(t, "assert:gateway-routed", func(t *testing.T) {
			assertE2EGatewayRequestRouted(t, state, lab, orch, fakeUpstream)
		})
		runE2EAssert(t, "assert:gateway-protocol-preserved", func(t *testing.T) {
			assertE2EGatewayProtocol(t, state, lab, orch, fakeUpstream)
		})
		runE2EAssert(t, "assert:trace-ingested", func(t *testing.T) {
			assertE2EObservabilityTraceIngested(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:generation-cost-provided", func(t *testing.T) {
			assertE2EGenerationCostProvided(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:shell-target-ready", func(t *testing.T) {
			assertE2EShellCheck(t, root, tb, lab, orch)
		})
		assertE2EStartedAgents(t, state, id, orch)

	})

	// Shared gateway code: the single-session adapters cover it, and a new start
	// would disturb the sessions that the other two follow.
	if expectations.readinessActions == nil {
		runE2EStep(t, "fixture:add-active-model-to-catalog@after-start", func(fixtureT *testing.T) {
			addedModel, restoreCatalog = addE2ECatalogModel(fixtureT, state, orch, "active")
			restore := restoreCatalog
			t.Cleanup(func() { restore(t) })
			gatewayBefore = e2eGatewayGeneration(fixtureT, state, ref)
		})
		runE2EStep(t, e2eCommandStepAt("changed-catalog", "up"), func(t *testing.T) {
			shown := e2eStderrOf(t, func() { runE2ECommand(t, root, tb, "up", lab, "--type", orch, "--skip-auth-check") })
			runE2EAssert(t, "assert:running-gateway-left-alone", func(t *testing.T) {
				assertE2EGatewayLeftAlone(t, state, ref, shown, gatewayBefore, addedModel)
			})
		})
		runE2EStep(t, e2eCommandStepAt("changed-catalog", "start"), func(t *testing.T) {
			shown := e2eStderrOf(t, func() { runE2ECommand(t, root, tb, "start", lab) })
			runE2EAssert(t, "assert:running-gateway-left-alone", func(t *testing.T) {
				assertE2EGatewayLeftAlone(t, state, ref, shown, gatewayBefore, addedModel)
			})
		})
		runE2EStep(t, "fixture:restore-catalog@after-start", func(t *testing.T) { restoreCatalog(t) })

		// A gateway serves a deprecated model only when the lab selects it, so --set must add it.
		runE2EStep(t, "fixture:add-deprecated-model-to-catalog", func(fixtureT *testing.T) {
			addedModel, restoreCatalog = addE2ECatalogModel(fixtureT, state, orch, "deprecated")
			restore := restoreCatalog
			t.Cleanup(func() { restore(t) })
			gatewayBefore = e2eGatewayGeneration(fixtureT, state, ref)
		})
		runE2EStep(t, e2eCommandStepAt("running-lab", "up", "--set=model=<added>"), func(t *testing.T) {
			shown := e2eStderrOf(t, func() {
				runE2ECommand(t, root, tb, "up", lab, "--type", orch, "--skip-auth-check", "--set", "model="+addedModel)
			})
			runE2EAssert(t, "assert:selected-model-served", func(t *testing.T) {
				require.Contains(t, shown, "Restarting the gateway of lab")
				require.NotEqual(t, gatewayBefore, e2eGatewayGeneration(t, state, ref))
				require.Contains(t, e2eServedModelNames(t, state, ref), addedModel)
			})
		})
		runE2EStep(t, e2eCommandStepAt("running-lab", "gateway", "--set=model=<former>"), func(t *testing.T) {
			runE2ECommand(t, root, tb, "gateway", lab, "--set", "model="+expectations.model)
			runE2EAssert(t, "assert:former-model-restored", func(t *testing.T) {
				require.NotContains(t, e2eServedModelNames(t, state, ref), addedModel)
			})
		})
		runE2EStep(t, "fixture:restore-catalog@after-former-model", func(t *testing.T) { restoreCatalog(t) })
		runE2EStep(t, e2eCommandStepAt("after-former-model", "start"), func(t *testing.T) {
			runE2ECommand(t, root, tb, "start", lab)
			assertE2EStartedAgents(t, state, id, orch)
		})
	}

	runE2EStep(t, "taxiway:observe[down]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "observe", "down")
		runE2EAssert(t, "assert:observability-stopped", func(t *testing.T) {
			assertE2EObservabilityStopped(t, state)
			assertE2EGatewayRuntimeRunning(t, state, lab, orch)
		})
	})

	runE2EStep(t, "taxiway:observe[up]", func(t *testing.T) {
		output := runE2ECommand(t, root, tb, "observe", "up")
		runE2EAssert(t, "assert:configured-gateway-needs-no-warning", func(t *testing.T) {
			require.NotContains(t, output, "gateway is not configured to send Langfuse traces")
			require.NotContains(t, output, "could not check")
		})
		runE2EAssert(t, "assert:observability-started", func(t *testing.T) {
			assertE2EObservabilityRunning(t, state)
			assertE2EGatewayRuntimeRunning(t, state, lab, orch)
		})
	})

	if expectations.readinessActions != nil {
		expectations.readinessActions(t, state, id, "after-start")
	} else {
		runE2EStep(t, "agent:send[controlled-readiness-probe]@after-start", func(t *testing.T) {
			observation := runE2EInteractiveProbe(t, state, id, "", orch)
			runE2EAssert(t, "assert:interactive-response-completed", func(t *testing.T) {
				assertE2EInteractiveObservation(t, observation, false)
			})
		})
	}

	runE2EStep(t, e2eCommandStepAt("after-start", "doctor"), func(t *testing.T) {
		output := runE2ECommand(t, root, tb, "doctor", lab)
		runE2EAssert(t, "assert:missing-agent-doctors-reported", func(t *testing.T) {
			for _, agent := range e2eAgents(t, state.RepoDir, orch) {
				require.Contains(t, output, fmt.Sprintf("agent %q has no doctor.sh", agent))
			}
		})
	})

	for _, args := range [][]string{{"destroy", "--yes", "--dry-run"}, {"observe", "rm", "--volumes", "--dry-run"}, {"observe", "reset", "--rotate-secrets", "--dry-run"}} {
		runE2EStep(t, "taxiway:"+strings.Join(args, " ")+"[rejected]", func(t *testing.T) {
			phaseStateBefore := captureE2EPhaseState(stateDir, id)
			_, _, err := execDockerRoot(t, root, tb, args...)
			require.ErrorContains(t, err, "unknown flag: --dry-run")
			runE2EAssert(t, "assert:runtime-preserved", func(t *testing.T) {
				running, err := state.Driver.Running(context.Background(), id)
				require.NoError(t, err)
				require.True(t, running)
				assertE2EGatewayRuntimeRunning(t, state, lab, orch)
				assertE2EObservabilityRunning(t, state)
				require.Equal(t, phaseStateBefore, captureE2EPhaseState(stateDir, id))
			})
		})
	}

	// A dry run must change no file, and a live agent writes its own at any time. For
	// Codex and Claude Code, each preview of a running lab below runs with the agent
	// frozen; it goes on right after.
	var downFrozen bool
	var downResume func(*testing.T)
	if expectations.readinessActions == nil {
		runE2EStep(t, "fixture:quiesce-owned-agent-before-down-preview", func(fixtureT *testing.T) {
			downFrozen, downResume = quiesceE2EDryRunAgent(t, fixtureT, state, id, orch)
		})
	}
	runE2EStep(t, "taxiway:down[--dry-run]", func(t *testing.T) {

		runningBefore, err := state.Driver.Running(context.Background(), id)
		require.NoError(t, err)
		ref := config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()}
		sidecar := e2eLabLiteLLMContainer(state, ref)
		sidecarStateBefore := e2eDockerContainerState(t, sidecar)
		output := runE2EDryRunCommand(t, root, tb, state, downFrozen, "down", lab)
		require.Contains(t, output, "Stopping lab runtime")
		require.Contains(t, output, "Stopping LiteLLM sidecar")
		runE2EAssert(t, "assert:lab-runtime-preserved", func(t *testing.T) {
			runningAfter, err := state.Driver.Running(context.Background(), id)
			require.NoError(t, err)
			require.Equal(t, runningBefore, runningAfter)
		})
		runE2EAssert(t, "assert:gateway-runtime-preserved", func(t *testing.T) {
			require.Equal(t, sidecarStateBefore, e2eDockerContainerState(t, sidecar))
		})
	})
	if downResume != nil {
		runE2EStep(t, "fixture:resume-owned-agent-after-down-preview", func(t *testing.T) { downResume(t) })
	}

	// Prepares down's hardest case: the proxy still has the route of another lab whose
	// network is gone, and has lost the observability network, which down must reconnect.
	scenarioT := t
	var restoreRemovedPeerRoute func()
	runE2EStep(t, "fixture:remove-owned-peer-network-before-down", func(t *testing.T) {
		proxy := state.proxyRuntime()
		network := proxy.ComposeProject + "-removed-peer"
		routeID := "lab:" + lab + "-removed-peer"
		out, err := exec.Command("docker", "network", "create",
			"--label", contextLabel+"="+proxy.Context, "--label", contextIDLabel+"="+proxy.ContextID, network).CombinedOutput()
		require.NoError(t, err, string(out))
		restored := false
		restoreRemovedPeerRoute = func() {
			if restored {
				return
			}
			_, err := removeProxyRoute(proxy.StateDir, routeID)
			require.NoError(scenarioT, err)
			if e2eDockerNetworkExists(scenarioT, network) {
				out, err := exec.Command("docker", "network", "rm", network).CombinedOutput()
				require.NoError(scenarioT, err, string(out))
			}
			// Set last, so that the cleanup retries a restore that failed.
			restored = true
		}
		scenarioT.Cleanup(restoreRemovedPeerRoute)
		_, err = upsertProxyRoute(proxy.StateDir, proxyRoute{
			ID: routeID, Kind: "lab", Host: lab + "-removed-peer.litellm.localhost",
			Upstream: "removed-peer:4000", Network: network,
		})
		require.NoError(t, err)
		out, err = exec.Command("docker", "network", "rm", network).CombinedOutput()
		require.NoError(t, err, string(out))
		// Down must reconnect this route, which comes after the missing one.
		out, err = exec.Command("docker", "network", "disconnect", state.observabilityRuntime().DockerNetwork(), proxy.Container).CombinedOutput()
		require.NoError(t, err, string(out))
	})

	runE2EStep(t, "taxiway:down", func(t *testing.T) {
		runE2ECommand(t, root, tb, "down", lab)
		runE2EAssert(t, "assert:lab-listed", func(t *testing.T) {
			assertE2EList(t, root, tb, lab, orch, "stopped", "started")
		})
		runE2EAssert(t, "assert:observability-preserved-with-missing-peer-network", func(t *testing.T) {
			assertE2EObservabilityRunning(t, state)
			require.True(t, waitForLangfuseViaProxy(state.proxyRuntime(), 30*time.Second), "proxy must still serve the unaffected observability route")
		})
	})
	// Removes the route that the fixture added, so that the next commands do not meet it.
	runE2EStep(t, "fixture:restore-owned-peer-route", func(t *testing.T) { restoreRemovedPeerRoute() })

	runE2EStep(t, e2eCommandStepAt("after-down", "up", "--type="+orch, "--skip-auth-check", "--dry-run"), func(t *testing.T) {
		runningBefore, err := state.Driver.Running(context.Background(), id)
		require.NoError(t, err)
		ref := config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()}
		sidecar := e2eLabLiteLLMContainer(state, ref)
		sidecarStateBefore := e2eDockerContainerState(t, sidecar)
		runE2EDryRunCommand(t, root, tb, state, false, "up", lab, "--type", orch, "--skip-auth-check")
		runE2EAssert(t, "assert:lab-runtime-preserved", func(t *testing.T) {
			runningAfter, err := state.Driver.Running(context.Background(), id)
			require.NoError(t, err)
			require.Equal(t, runningBefore, runningAfter)
		})
		runE2EAssert(t, "assert:gateway-runtime-preserved", func(t *testing.T) {
			require.Equal(t, sidecarStateBefore, e2eDockerContainerState(t, sidecar))
		})
	})

	runE2EStep(t, e2eCommandStepAt("after-down", "up", "--type="+orch, "--skip-auth-check"), func(t *testing.T) {
		runE2ECommand(t, root, tb, "up", lab, "--type", orch, "--skip-auth-check")
		runE2EAssert(t, "assert:lab-listed", func(t *testing.T) {
			assertE2EList(t, root, tb, lab, orch, "running", "started")
		})
		runE2EAssert(t, "assert:gateway-models-priced", func(t *testing.T) {
			assertE2EGatewayModelsPriced(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:gateway-routed", func(t *testing.T) {
			assertE2EGatewayRequestRouted(t, state, lab, orch, fakeUpstream)
		})
		runE2EAssert(t, "assert:gateway-protocol-preserved", func(t *testing.T) {
			assertE2EGatewayProtocol(t, state, lab, orch, fakeUpstream)
		})
		runE2EAssert(t, "assert:trace-ingested", func(t *testing.T) {
			assertE2EObservabilityTraceIngested(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:shell-target-ready", func(t *testing.T) {
			assertE2EShellCheck(t, root, tb, lab, orch)
		})
		assertE2EStartedAgents(t, state, id, orch)

	})

	if expectations.readinessActions != nil {
		expectations.readinessActions(t, state, id, "after-up")
	} else {
		runE2EStep(t, "agent:send[controlled-readiness-probe]@after-up", func(t *testing.T) {
			observation := runE2EInteractiveProbe(t, state, id, "", orch)
			runE2EAssert(t, "assert:interactive-response-completed", func(t *testing.T) {
				assertE2EInteractiveObservation(t, observation, false)
			})
		})
	}
	if expectations.checkHandoff != nil {
		expectations.checkHandoff(t, state, id)
		if expectations.readinessActions != nil {
			expectations.readinessActions(t, state, id, "after-handoff")
		}
	}

	runE2EStep(t, e2eCommandStepAt("after-up", "doctor"), func(t *testing.T) {
		runE2ECommand(t, root, tb, "doctor", lab)
	})

	runE2ERecordScenario(t, root, tb, state, lab, orch)

	restartSidecar := e2eLabLiteLLMContainer(state, config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()})
	manifest, err := config.LoadOrchManifest(state.RepoDir, orch)
	require.NoError(t, err)
	downLabAndGateway := func(t *testing.T) {
		_, errOut, err := execDockerRoot(t, root, tb, "down", lab)
		require.NoError(t, err, errOut)
		runE2EAssert(t, "assert:agents-stopped-before-lab", func(t *testing.T) {
			require.Equal(t, manifest.StopBeforeDown, strings.Contains(errOut, "Stopping its agents first"), errOut)
			require.NotContains(t, errOut, "stopping the lab anyway")
		})
		runE2EAssert(t, "assert:gateway-stopped-with-lab", func(t *testing.T) {
			require.NotEqual(t, "running", e2eDockerContainerState(t, restartSidecar))
		})
	}
	assertGatewayRestarted := func(t *testing.T) {
		require.Equal(t, "running", e2eDockerContainerState(t, restartSidecar))
	}
	assertLabRestarted := func(t *testing.T) {
		runE2EAssert(t, "assert:lab-listed", func(t *testing.T) {
			assertE2EList(t, root, tb, lab, orch, "running", "started")
		})
		runE2EAssert(t, "assert:shell-target-ready", func(t *testing.T) {
			assertE2EShellCheck(t, root, tb, lab, orch)
		})
		if expectations.assertRestarted != nil {
			runE2EAssert(t, "assert:no-agent-held-after-restarts", func(t *testing.T) {
				expectations.assertRestarted(t, state, id)
			})
		}
	}
	runE2EStep(t, "taxiway:down@before-create", downLabAndGateway)
	runE2EStep(t, "taxiway:create[stopped-lab]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "create", lab, "--type", orch)
		runE2EAssert(t, "assert:gateway-restarted-with-lab", assertGatewayRestarted)
	})
	runE2EStep(t, "taxiway:start@after-create", func(t *testing.T) {
		runE2ECommand(t, root, tb, "start", lab)
		assertLabRestarted(t)
	})
	runE2EStep(t, "taxiway:down@before-up-from-start", downLabAndGateway)
	runE2EStep(t, "taxiway:up[--from=start,stopped-lab]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "up", lab, "--from", "start")
		runE2EAssert(t, "assert:gateway-restarted-with-lab", assertGatewayRestarted)
		assertLabRestarted(t)
	})

	runE2EStep(t, "taxiway:reset[confirmation-required]", func(t *testing.T) {
		before, err := os.ReadDir(phases.Dir(stateDir, id))
		require.NoError(t, err)
		require.NotEmpty(t, before)
		answerPrompt(t, "")
		_, _, err = execDockerRoot(t, root, tb, "reset", lab)
		require.ErrorContains(t, err, "--yes")
		answerPrompt(t, "n\n")
		refused, _, err := execDockerRoot(t, root, tb, "reset", lab)
		require.NoError(t, err)
		require.Contains(t, refused, "Aborted.")
		for _, input := range []string{"printf 'n\\n' |", "true |"} {
			var output bytes.Buffer
			result, err := state.Driver.Exec(context.Background(), id, driver.ExecRequest{
				Argv:   []string{"bash", "-lc", input + " bash /lab/infra/commands/reset.sh"},
				Stdout: &output,
			})
			require.NoError(t, err)
			require.Equal(t, 0, result.ExitCode)
			require.Contains(t, output.String(), "Aborted.")
		}
		after, err := os.ReadDir(phases.Dir(stateDir, id))
		require.NoError(t, err)
		require.Equal(t, before, after)
		assertE2EFixtureWorkspace(t, state, id, orch)
	})

	// Run both previews before reset deletes the native client's working
	// directory: its tmux session need not survive that deletion.
	var resetFrozen bool
	var resetResume func(*testing.T)
	if expectations.readinessActions == nil {
		runE2EStep(t, "fixture:quiesce-owned-agent-before-reset-preview", func(fixtureT *testing.T) {
			resetFrozen, resetResume = quiesceE2EDryRunAgent(t, fixtureT, state, id, orch)
		})
	}
	runE2EStep(t, "taxiway:reset[--yes,--dry-run]", func(t *testing.T) {

		phaseStateBefore := captureE2EPhaseState(stateDir, id)
		output := runE2EDryRunCommand(t, root, tb, state, resetFrozen, "reset", "--yes", lab)
		if expectations.resetStopLabel != "" {
			require.Contains(t, output, expectations.resetStopLabel)
			require.Less(t, strings.Index(output, expectations.resetStopLabel), strings.Index(output, "Clearing /lab/work contents"),
				"the adapter stops its services before reset clears the workspace")
		}
		require.Contains(t, output, "Clearing /lab/work contents")
		require.Contains(t, output, "Clearing lifecycle phase markers")
		require.Equal(t, 1, strings.Count(output, "No changes were made."))
		runE2EAssert(t, "assert:phase-markers-preserved", func(t *testing.T) { require.Equal(t, phaseStateBefore, captureE2EPhaseState(stateDir, id)) })
	})
	if resetResume != nil {
		runE2EStep(t, "fixture:resume-owned-agent-after-reset-preview", func(t *testing.T) { resetResume(t) })
	}

	var rmFrozen bool
	var rmResume func(*testing.T)
	if expectations.readinessActions == nil {
		runE2EStep(t, "fixture:quiesce-owned-agent-before-rm-preview", func(fixtureT *testing.T) {
			rmFrozen, rmResume = quiesceE2EDryRunAgent(t, fixtureT, state, id, orch)
		})
	}
	runE2EStep(t, "taxiway:rm[--yes,--dry-run]", func(t *testing.T) {
		runE2EAssert(t, "assert:workspace-populated-before-preview", func(t *testing.T) {
			assertE2EFixtureWorkspace(t, state, id, orch)
		})
		existedBefore, err := state.Driver.Exists(context.Background(), id)
		require.NoError(t, err)
		ref := config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()}
		sidecar := e2eLabLiteLLMContainer(state, ref)
		sidecarStateBefore := e2eDockerContainerState(t, sidecar)
		output := runE2EDryRunCommand(t, root, tb, state, rmFrozen, "rm", "--yes", lab)
		require.Contains(t, output, "Deleting lab runtime and storage")
		require.Contains(t, output, "Clearing lifecycle phase markers")
		runE2EAssert(t, "assert:lab-runtime-preserved", func(t *testing.T) {
			existsAfter, err := state.Driver.Exists(context.Background(), id)
			require.NoError(t, err)
			require.Equal(t, existedBefore, existsAfter)
		})
		runE2EAssert(t, "assert:gateway-runtime-preserved", func(t *testing.T) {
			require.Equal(t, sidecarStateBefore, e2eDockerContainerState(t, sidecar))
		})
	})

	if rmResume != nil {
		runE2EStep(t, "fixture:resume-owned-agent-after-rm-preview", func(t *testing.T) { rmResume(t) })
	}
	runE2EStep(t, "taxiway:reset[--yes]", func(t *testing.T) {
		if expectations.assertServicesRunning != nil {
			runE2EAssert(t, "assert:orchestrator-services-running", func(t *testing.T) {
				expectations.assertServicesRunning(t, state, id)
			})
		}
		runE2ECommand(t, root, tb, "reset", "--yes", lab)
		_, err := os.Stat(phases.Dir(stateDir, id))
		require.True(t, os.IsNotExist(err), "successful reset clears lifecycle markers")
		if expectations.assertServicesStopped != nil {
			runE2EAssert(t, "assert:orchestrator-services-stopped", func(t *testing.T) {
				expectations.assertServicesStopped(t, state, id)
			})
		}
		runE2EAssert(t, "assert:no-orphan-zombies", func(t *testing.T) {
			assertE2ENoOrphanZombies(t, state, id)
		})
		runE2EAssert(t, "assert:lab-listed", func(t *testing.T) {
			assertE2EList(t, root, tb, lab, orch, "degraded", "-")
		})
	})
	runE2EStep(t, "taxiway:rm[--yes]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "rm", "--yes", lab)
		runE2EAssert(t, "assert:lab-removed", func(t *testing.T) {
			exists, err := state.Driver.Exists(context.Background(), id)
			require.NoError(t, err)
			require.False(t, exists)
		})
	})

	runE2EStep(t, "taxiway:destroy[--yes]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "destroy", "--yes")
		runE2EAssert(t, "assert:runtime-destroyed", func(t *testing.T) {
			assertE2ERuntimeDestroyed(t, state)
		})
	})
}

func testE2EOrchestratorUp(t *testing.T, orch string) {
	t.Helper()
	expectations := e2eExpectations(t, orch)
	requireDockerOrSkip(t)

	scope := e2eOrchestratorScope(orch, "up")
	configureE2EScenarioEnvironment(t, scope)
	id := uniqueDockerID(t, orch, "up")
	lab := labNameFromID(id)
	fakeUpstream := startE2EFakeModelUpstream(t)
	root, state, tb := buildRealOrchestratorDockerRoot(t, orch, scope)
	cleanupE2EOrchestratorLab(t, state, id, lab, orch)
	configureE2ELiteLLMModelCatalog(t, state, fakeUpstream.baseURL)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)

	runE2EStep(t, "taxiway:init", func(t *testing.T) {
		ensureE2ERuntimeInitialized(t, root, tb)
		runE2EAssert(t, "assert:runtime-initialized", func(t *testing.T) {
			assertE2EObservabilityRunning(t, state)
		})
	})

	// Once per orchestrator is enough: `up` refuses the model before it creates or starts anything.
	runE2EInvalidModelSelections(t, root, tb, state, id, lab, orch)
	if orch == "codex" {
		runE2EStep(t, "taxiway:up[--type=codex,missing-login,rejected]", func(t *testing.T) {
			t.Setenv("TAXIWAY_AUTH_DIR", t.TempDir())
			_, _, err := execDockerRoot(t, root, tb, "up", lab, "--type", orch, "--set", "model="+expectations.model)
			runE2EAssert(t, "assert:missing-login-rejected", func(t *testing.T) {
				require.ErrorContains(t, err, "Codex credentials are not configured")
			})
			runE2EAssert(t, "assert:lab-and-state-absent", func(t *testing.T) {
				exists, err := state.Driver.Exists(context.Background(), id)
				require.NoError(t, err)
				require.False(t, exists, "a missing login must not create a lab")
				// The first folder holds the lab's Git copy and recordings; the second, ref.json,
				// created_at and the phase markers.
				require.NoDirExists(t, filepath.Join(stateDir, lab), "a missing login must not write lab state")
				require.NoDirExists(t, filepath.Join(stateDir, config.LabDirOf(id)), "a missing login must not write lab state")
			})
		})
	}

	runE2EStep(t, fmt.Sprintf("taxiway:up[--type=%s,--repo=<fixture>,--skip-auth-check]", orch), func(t *testing.T) {
		args := []string{"up", lab, "--type", orch, "--repo", e2eFixtureRepoURL, "--skip-auth-check", "--set", "auth_mode=api-key", "--set", "model=" + expectations.model, "--set", e2eHarnessPin(orch)}
		for _, setting := range expectations.upSettings {
			args = append(args, "--set", setting)
		}
		runE2ECommand(t, root, tb, args...)
		runE2EAssert(t, "assert:phase-started", func(t *testing.T) {
			assertE2EPhase(t, stateDir, id, phases.PhaseStart)
		})
		runE2EAssert(t, "assert:lab-has-installed-scripts", func(t *testing.T) {
			assertE2ELabHasInstalledScripts(t, state, id)
		})
		runE2EAssert(t, "assert:docker-resources-labelled", func(t *testing.T) {
			assertE2EDockerResourcesLabelled(t, state)
		})
		runE2EAssert(t, "assert:node-toolchain-ready", func(t *testing.T) {
			assertE2ENodeToolchain(t, state, id)
		})
		runE2EAssert(t, "assert:asciinema-version", func(t *testing.T) {
			assertE2EAsciinemaVersion(t, state, id)
		})
		runE2EAssert(t, "assert:lab-listed", func(t *testing.T) {
			assertE2EList(t, root, tb, lab, orch, "running", "started")
		})
		runE2EAssert(t, expectations.workspaceAssertion, func(t *testing.T) {
			assertE2EFixtureWorkspace(t, state, id, orch)
		})
		runE2EAssert(t, "assert:workspace-mirror-trusted", func(t *testing.T) {
			assertE2EWorkspaceMirrorTrusted(t, state, id)
		})
		runE2EAssert(t, "assert:gateway-started", func(t *testing.T) {
			assertE2EGatewayRuntimeRunning(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:gateway-models-priced", func(t *testing.T) {
			assertE2EGatewayModelsPriced(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:gateway-routed", func(t *testing.T) {
			assertE2EGatewayRequestRouted(t, state, lab, orch, fakeUpstream)
		})
		runE2EAssert(t, "assert:gateway-protocol-preserved", func(t *testing.T) {
			assertE2EGatewayProtocol(t, state, lab, orch, fakeUpstream)
		})
		runE2EAssert(t, "assert:trace-ingested", func(t *testing.T) {
			assertE2EObservabilityTraceIngested(t, state, lab, orch)
		})
		runE2EAssert(t, "assert:generation-cost-provided", func(t *testing.T) {
			assertE2EGenerationCostProvided(t, state, lab, orch)
		})
		if orch == "codex" {
			runE2EAssert(t, "assert:shell-target-ready", func(t *testing.T) { assertE2EShellCheck(t, root, tb, lab, orch) })

			assertE2EStartedAgents(t, state, id, orch)
		}

	})

	if orch == "claude-code" {
		runE2EStep(t, "agent:send[first-run-readiness-probe]", func(t *testing.T) {
			observation := runE2EInteractiveProbe(t, state, id, "", orch)
			runE2EAssert(t, "assert:first-run-dialog-rejects-readiness", func(t *testing.T) {
				assertE2EInteractiveObservation(t, observation, true)
			})
		})
	}
	if orch != "codex" {
		// Up started the agents in their first-run dialog. Stop them, so that they read the
		// completed onboarding when `taxiway start` starts them again.
		runE2EStep(t, "fixture:stop-agents-before-native-onboarding", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			script := "tmux kill-session -t claude-code"
			if orch == "gastown" {
				// Native reversible pause preserves workspaces. Force only stops
				// owned guest processes, avoiding keystrokes into first-run dialogs.
				script = "cd /lab/work/gt && gt down --quiet --force"
			}
			if orch == "gascity" {
				// Native stop keeps the city and its durable sessions.
				// gc stop can time out on its bead store's proxy lock while a
				// patrol holds it; one bounded retry keeps the first error on stderr.
				script = `export PATH="$HOME/.local/bin:$PATH"; cd /lab/work/gc &&
{ timeout 180 gc stop --force /lab/work/gc || { echo "retrying gc stop once" >&2; sleep 5; timeout 180 gc stop --force /lab/work/gc; }; } &&
timeout 120 gc supervisor stop --wait`
			}
			var stderr bytes.Buffer
			res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"bash", "-lc", script}, Stderr: &stderr})
			require.NoError(t, err)
			require.Zero(t, res.ExitCode, redactE2EDiagnosticSecrets(stderr.String()))
			if strings.Contains(stderr.String(), "retrying gc stop once") {
				t.Logf("gc stop needed its retry; first attempt: %s", redactE2EDiagnosticSecrets(stderr.String()))
			}
		})
		runE2EStep(t, "fixture:complete-native-onboarding", func(t *testing.T) {
			configureE2ECompletedClaudeOnboarding(t, state, id, orch)
		})
		runE2EStep(t, "taxiway:start[completed-native-onboarding-fixture]", func(t *testing.T) {
			runE2ECommand(t, root, tb, "start", lab)
			runE2EAssert(t, "assert:shell-target-ready", func(t *testing.T) { assertE2EShellCheck(t, root, tb, lab, orch) })
			assertE2EStartedAgents(t, state, id, orch)
		})
	}

	if expectations.readinessActions != nil {
		expectations.readinessActions(t, state, id, "after-start")
	} else {
		runE2EInteractiveShell(t, state, id, lab, orch)
	}
	if orch == "codex" {
		// Also checks that a rejected request does not complete, which the shell does not.
		runE2EStep(t, "agent:send[controlled-readiness-probe]", func(t *testing.T) {
			observation := runE2EInteractiveProbe(t, state, id, "", orch)
			runE2EAssert(t, "assert:interactive-response-completed", func(t *testing.T) {
				assertE2EInteractiveObservation(t, observation, false)
			})
		})
	}

	runE2EStep(t, "taxiway:doctor", func(t *testing.T) {
		runE2ECommand(t, root, tb, "doctor", lab)
	})

	runE2EStep(t, "taxiway:rm[--yes]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "rm", "--yes", lab)
		runE2EAssert(t, "assert:lab-removed", func(t *testing.T) {
			exists, err := state.Driver.Exists(context.Background(), id)
			require.NoError(t, err)
			require.False(t, exists)
		})
	})

	runE2EStep(t, "taxiway:destroy[--yes]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "destroy", "--yes")
		runE2EAssert(t, "assert:runtime-destroyed", func(t *testing.T) {
			assertE2ERuntimeDestroyed(t, state)
		})
	})
}

func buildRealOrchestratorDockerRoot(t *testing.T, orch, scope string) (*cobra.Command, *RootState, *dockerTestBuf) {
	t.Helper()

	tmp := filepath.Join(e2eScenarioRoot(t, scope), "repo")
	stateDir := e2eLabStateDir()
	require.NoError(t, os.MkdirAll(stateDir, 0o700))

	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "infra"), 0o755))
	copyRuntimeTree(t, filepath.Join("infra", "agents"), filepath.Join(tmp, "infra", "agents"))
	copyRuntimeTree(t, filepath.Join("infra", "commands"), filepath.Join(tmp, "infra", "commands"))
	copyRuntimeTree(t, filepath.Join("infra", "gateway"), filepath.Join(tmp, "infra", "gateway"))
	copyRuntimeTree(t, filepath.Join("infra", "observability"), filepath.Join(tmp, "infra", "observability"))
	copyRuntimeTree(t, filepath.Join("infra", "trace"), filepath.Join(tmp, "infra", "trace"))
	copyRuntimeTree(t, filepath.Join("infra", "workspace"), filepath.Join(tmp, "infra", "workspace"))

	copyRuntimeTree(t, filepath.Join("orchestrators", orch), filepath.Join(tmp, "orchestrators", orch))
	for _, agent := range e2eAgents(t, tmp, orch) {
		copyRuntimeTree(t, filepath.Join("agents", agent), filepath.Join(tmp, "agents", agent))
	}
	d := driver.NewDockerDriver(stateDir)
	state := &RootState{
		RepoDir: tmp,
		Flags: GlobalFlags{
			DryRun:   false,
			StateDir: stateDir,
		},
		Driver: d,
	}
	state.Observability = e2eObservabilityRuntime(t)
	requireE2ERuntimeIsolated(t, state)

	tb := &dockerTestBuf{}
	root := &cobra.Command{Use: "taxiway", SilenceUsage: true}
	root.SetOut(&tb.out)
	root.SetErr(&tb.err)
	root.PersistentPreRun = func(_ *cobra.Command, _ []string) {
		state.Driver = d
		if state.Flags.DryRun {
			state.Driver = driver.NewDryRun(d)
		}
	}
	root.PersistentPostRun = func(_ *cobra.Command, _ []string) {
		state.Driver = d
	}
	root.AddCommand(
		newUpCmd(state),
		newPrepareCmd(state),
		newRunCmd(state),
		newCreateCmd(state),
		newBootstrapCmd(state),
		newInstallCmd(state),
		newVerifyCmd(state),
		newGatewayCmd(state),
		newWorkspaceCmd(state),
		newCredentialsCmd(state),
		newLabAuthCmd(state),
		newStartCmd(state),
		newShellCmd(state),
		newListCmd(state),
		newRecordCmd(state),
		newDoctorCmd(state),
		newDownCmd(state),
		newRmCmd(state),
		newResetCmd(state),
		newInitCmd(state),
		newStatusCmd(state),
		newAccessCmd(state),
		newRepairCmd(state),
		newDestroyCmd(state),
		newObserveCmd(state),
	)
	return root, state, tb
}

func cleanupE2EOrchestratorLab(t *testing.T, state *RootState, id, lab, orch string) {
	t.Helper()
	t.Cleanup(func() {
		cleanupDriver := driver.NewDockerDriver(config.StateDir(state.Flags.StateDir, state.RepoDir))
		state.Driver = cleanupDriver
		ref := config.LabRef{Lab: lab, Orch: orch, Driver: cleanupDriver.Name()}
		if err := removeLabLiteLLMSidecar(context.Background(), state, ref); err != nil {
			t.Logf("cleanup LiteLLM sidecar for %s: %v", lab, err)
		}
		if err := cleanupDriver.Delete(context.Background(), id); err != nil {
			t.Logf("cleanup lab %s: %v", lab, err)
		}
	})
}

func quiesceE2EDryRunAgent(owner, t *testing.T, state *RootState, id, orch string) (bool, func(*testing.T)) {
	t.Helper()
	if orch != "codex" && orch != "claude-code" {
		return false, func(*testing.T) {}
	}
	// A restarted native client writes and removes temporary/session files
	// asynchronously.
	// Freeze only this fixture's pane process tree while checking that preview
	// preserves every file, then resume even if the assertion fails.
	var stopped bytes.Buffer
	var stoppedErr bytes.Buffer
	var sessionsBefore bytes.Buffer
	var once sync.Once
	resume := func(t *testing.T) {
		once.Do(func() {
			pids := strings.Fields(stopped.String())
			if len(pids) == 0 {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			// Descendants resume before their tmux server.
			for left, right := 0, len(pids)-1; left < right; left, right = left+1, right-1 {
				pids[left], pids[right] = pids[right], pids[left]
			}
			var resumeErr bytes.Buffer
			result, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: append([]string{"bash", "-c", `set -u
failed=0
for pid in "$@"; do
  if [[ -e /proc/$pid/stat ]] && ! kill -CONT "$pid"; then
    # A terminated child is harmless; continue so the server always resumes.
    [[ ! -e /proc/$pid/stat ]] || failed=1
  fi
done
exit "$failed"`, "resume-owned-agent"}, pids...), Stderr: &resumeErr})
			require.NoError(t, err)
			require.Zero(t, result.ExitCode, "resume this fixture's suspended processes: %s", resumeErr.String())
			var sessionsAfter bytes.Buffer
			result, err = state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"tmux", "list-sessions", "-F", "session|#{session_name}|#{session_id}"}, Stdout: &sessionsAfter})
			require.NoError(t, err)
			require.Zero(t, result.ExitCode)
			require.Equal(t, sessionsBefore.String(), sessionsAfter.String(), "preview preserves native tmux sessions across verified quiescence")
			var paneAfter bytes.Buffer
			result, err = state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"tmux", "display-message", "-p", "-t", orch, "#{pane_dead}"}, Stdout: &paneAfter})
			require.NoError(t, err)
			require.Zero(t, result.ExitCode)
			require.Equal(t, "0", strings.TrimSpace(paneAfter.String()), "native fixture remains alive after resume")
		})
	}
	owner.Cleanup(func() { resume(owner) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"tmux", "list-sessions", "-F", "session|#{session_name}|#{session_id}"}, Stdout: &sessionsBefore})
	require.NoError(t, err)
	require.Zero(t, result.ExitCode)
	result, err = state.Driver.Exec(ctx, id, driver.ExecRequest{
		Argv: []string{"bash", "-c", `set -euo pipefail
freeze_tree() {
  kill -STOP "$1"
  printf '%s\n' "$1"
  local deadline=$((SECONDS + 5)) state
  while [[ -e /proc/$1/stat ]]; do
    stat=$(cat "/proc/$1/stat")
    fields="${stat##*) }"
    state="${fields%% *}"
    [[ "$state" != Z ]] || return 0 # Already terminated; cannot write files.
    [[ "$state" == T || "$state" == t ]] && break
    (( SECONDS < deadline )) || { printf 'owned PID %s did not stop (state=%s)\n' "$1" "$state" >&2; return 1; }
    sleep 0.05
  done
  [[ -e /proc/$1/stat ]] || return 0
  [[ -r /proc/$1/task/$1/children ]] || {
    printf 'snapshot quiescence requires readable /proc/PID/task/PID/children (CONFIG_PROC_CHILDREN)\n' >&2
    return 1
  }
  local child children
  children=$(cat "/proc/$1/task/$1/children")
  for child in $children; do [[ ! -e /proc/$child/stat ]] || freeze_tree "$child"; done
}
pid=$(tmux display-message -p -t "$1" '#{pane_pid}')
[[ "$pid" =~ ^[0-9]+$ ]] && (( pid > 1 ))
server=$(tmux display-message -p -t "$1" '#{pid}')
[[ "$server" =~ ^[0-9]+$ ]] && (( server > 1 ))
python3 - "$pid" "$server" <<'PY'
import os, pathlib, sys
pane, server = sys.argv[1:]
assert pathlib.Path('/proc', server).stat().st_uid == os.getuid(), 'server must belong to this fixture user'
assert pathlib.Path('/proc', server, 'comm').read_text().strip().startswith('tmux'), 'owned parent must be tmux'
assert pathlib.Path('/proc', pane, 'stat').read_text().rsplit(')', 1)[1].split()[1] == server, 'pane must be child of this owned server'
PY
# tmux resumes stopped pane leaders; freeze this owned server first.
freeze_tree "$server"`, "freeze-owned-agent", orch},
		Stdout: &stopped,
		Stderr: &stoppedErr,
	})
	require.NoError(t, err)
	require.Zero(t, result.ExitCode, "freeze owned pane: %s", stoppedErr.String())
	require.NotEmpty(t, strings.Fields(stopped.String()))
	var metadata bytes.Buffer
	result, err = state.Driver.Exec(ctx, id, driver.ExecRequest{
		Argv: []string{"python3", "-c", `import pathlib, sys
for pid in ' '.join(sys.argv[1:]).split():
    path = pathlib.Path('/proc') / pid / 'stat'
    if path.exists():
        fields = path.read_text().rsplit(')', 1)[1].split()
        print('suspended PID=%s PPID=%s state=%s' % (pid, fields[1], fields[0]))
    else:
        print('suspended PID=%s missing' % pid)
for path in (pathlib.Path.home() / '.claude/sessions').glob('*.json'):
    pid = path.stem
    stat = pathlib.Path('/proc') / pid / 'stat'
    fields = stat.read_text().rsplit(')', 1)[1].split() if stat.exists() else []
    print('session PID=%s state=%s' % (pid, fields[0] if fields else 'missing'))
`, strings.TrimSpace(stopped.String())}, Stdout: &metadata,
	})
	require.NoError(t, err)
	require.Zero(t, result.ExitCode)
	t.Log(metadata.String())
	return true, resume
}

func runE2EDryRunCommand(t *testing.T, root *cobra.Command, tb *dockerTestBuf, state *RootState, frozenTmux bool, args ...string) string {
	t.Helper()
	before := captureE2EDryRunRuntime(t, state, frozenTmux)
	dryRunArgs := append(append([]string(nil), args...), "--dry-run")
	output := runE2ECommand(t, root, tb, dryRunArgs...)
	runE2EAssert(t, "assert:runtime-and-files-preserved", func(t *testing.T) {
		after := captureE2EDryRunRuntime(t, state, frozenTmux)
		var changed []string
		for path, digest := range before {
			if after[path] != digest {
				changed = append(changed, path)
			}
		}
		for path := range after {
			if _, existed := before[path]; !existed {
				changed = append(changed, path)
			}
		}
		sort.Strings(changed)
		require.Empty(t, changed, "preview must preserve Docker resources, credentials, gateway configuration, lab settings, and workspace files")
	})
	return output
}

func captureE2EDryRunRuntime(t *testing.T, state *RootState, frozenTmux bool) map[string]string {
	t.Helper()
	hash := sha256.New()
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	for _, directory := range []string{stateDir, authStateDir(state), state.proxyRuntime().StateDir, observabilityStateDir(state)} {
		err := filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			fmt.Fprintf(hash, "%s %s\n", path, info.Mode())
			if info.Mode().IsRegular() {
				contents, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				_, _ = hash.Write(contents)
			}
			return nil
		})
		require.NoError(t, err)
	}
	prefix := "taxiway-e2e-" + state.Observability.ContextID
	for _, args := range [][]string{
		{"ps", "-a", "--filter", "name=" + prefix, "--format", "{{.ID}} {{.Names}} {{.State}}"},
		{"network", "ls", "--filter", "name=" + prefix, "--format", "{{.ID}} {{.Name}}"},
		{"volume", "ls", "--filter", "name=" + prefix, "--format", "{{.Name}}"},
	} {
		output, err := exec.Command("docker", args...).Output()
		require.NoError(t, err)
		lines := strings.Split(strings.TrimSpace(string(output)), "\n")
		sort.Strings(lines)
		fmt.Fprintln(hash, strings.Join(lines, "\n"))
	}
	snapshot := map[string]string{"host state and Docker resources": fmt.Sprintf("%x", hash.Sum(nil))}
	refs, err := collectDestroyLabRefs(stateDir)
	require.NoError(t, err)
	d := driver.NewDockerDriver(stateDir)
	for _, ref := range refs {
		id := idName(ref.Lab)
		running, err := d.Running(context.Background(), id)
		require.NoError(t, err)
		if !running {
			continue
		}
		var output, diagnostic bytes.Buffer
		args := []string{"bash", "-c", `set -Eeuo pipefail
operation=initialization
trap 'printf "snapshot operation=%s exit=%s\n" "$operation" "$?" >&2' ERR
mode=$1
shift
runtime=()
while [[ "$1" != -- ]]; do
  pattern=$1
  [[ "$pattern" = /* ]] || pattern="$HOME/$pattern"
  runtime+=("$pattern")
  shift
done
shift
volatile=()
for pattern in "$@"; do
  [[ "$pattern" = /* ]] || pattern="$HOME/$pattern"
  volatile+=("$pattern")
done
# Bootstrap preview runs before Python is installed: use only base-image tools.
listing_dir=$(mktemp -d)
trap 'rm -rf -- "$listing_dir"' EXIT
matches() {
  local path=$1 pattern
  shift
  for pattern in "$@"; do
    [[ "$path" == $pattern ]] && return 0
  done
  return 1
}
snapshot() {
  local path=$1 metadata kind listing entry
  local -a entries
  # Claude's history lock is a directory created/removed during normal work.
  # Filter its name before stat or descent; find may inspect it before -path.
  if matches "$path" "${volatile[@]}"; then
    return
  fi
  operation=entry-metadata
  metadata=$(stat -c '%a %f' -- "$path")
  printf 'mode|%s|%s\n' "${metadata%% *}" "$path"
  if matches "$path" "${runtime[@]}"; then
    return
  fi
  # One checked, non-dereferencing lookup supplies both mode and file type.
  kind=$((16#${metadata#* } & 0170000))
  case "$kind" in
    16384)
      operation=directory-entries
      listing=$(mktemp "$listing_dir/entries.XXXXXX")
      # Unsorted, literal names require no child metadata. A checked file,
      # unlike process substitution or globbing, preserves listing failures.
      ls -A -U -1 --zero --color=never --quoting-style=literal --indicator-style=none -- "$path" > "$listing"
      mapfile -d '' -t entries < "$listing"
      rm -- "$listing"
      for entry in "${entries[@]}"; do
        snapshot "$path/$entry"
      done
      ;;
    32768)
      operation=file-digest
      sha256sum -- "$path"
      ;;
  esac
}
for path in "$HOME/.config/taxiway" "$HOME/.codex" "$HOME/.claude" /lab/work; do
  # Uninstalled roots may be absent; errors after enumeration remain fatal.
  if [[ -d "$path" ]]; then
    snapshot "$path"
  fi
done
if [[ "$mode" != frozen ]] && command -v tmux >/dev/null 2>&1; then
  tmux list-sessions -F 'session|#{session_name}|#{session_id}' 2>/dev/null || true
fi`, "capture-preview"}
		args = append(args, e2eDryRunSnapshotExclusionArgs(t, state.RepoDir, ref.Orch, frozenTmux)...)
		result, err := d.Exec(context.Background(), id, driver.ExecRequest{
			Argv:   args,
			Stdout: &output,
			Stderr: &diagnostic,
		})
		message := redactE2EDiagnosticSecrets(diagnostic.String())
		if len(message) > 4096 {
			message = "[truncated] " + message[len(message)-4096:]
		}
		require.NoError(t, err, "snapshot lab %s: %s", ref.Lab, message)
		require.Zero(t, result.ExitCode, "snapshot lab %s: %s", ref.Lab, message)
		for _, line := range strings.Split(strings.TrimSpace(output.String()), "\n") {
			if strings.HasPrefix(line, "session|") {
				fields := strings.SplitN(line, "|", 3)
				snapshot[ref.Lab+":tmux:"+fields[1]] = fields[2]
			} else if strings.HasPrefix(line, "mode|") {
				fields := strings.SplitN(line, "|", 3)
				key := ref.Lab + ":" + fields[2]
				snapshot[key] = fields[1]
			} else if len(line) > 66 {
				key := ref.Lab + ":" + line[66:]
				snapshot[key] += ":" + line[:64]
			}
		}
	}
	return snapshot
}

type e2eDryRunExclusions struct {
	runtime  []string // Preserve these paths' modes, but omit their contents.
	volatile []string // Omit these independently created or removed files entirely.
}

// Relative patterns are rooted at the guest home; absolute patterns stay absolute.
var e2eAgentDryRunExclusions = map[string]e2eDryRunExclusions{
	"claude-code": {
		runtime: []string{
			".claude/projects",        // Native conversation transcripts grow during a session.
			".claude/sessions",        // Native session metadata follows running processes.
			".claude/session-env",     // Native sessions create and clean up per-session hook environments.
			".claude/todos",           // Native task lists change during agent work.
			".claude/shell-snapshots", // Native shell state is captured independently of previews.
			".claude/file-history",    // Native edit history changes during agent work.
			".claude/statsig",         // Native telemetry is refreshed in the background.
		},
		volatile: []string{
			".claude/backups/.claude.json.backup.+([0-9])", // Native config saves rotate derived timestamped backups.
			".claude/history.jsonl",                        // Native prompt history grows during sessions.
			".claude/history.jsonl.lock",                   // The prompt-history writer creates/removes this lock directory.
			".claude/policy-limits*.stamp.json",            // Native policy-limit cache stamps are refreshed.
			".claude/remote-settings.json.synced-at",       // Background policy sync updates its timestamp.
			".claude/.last-cleanup",                        // Native cleanup updates its own timestamp.
		},
	},
	"codex": {
		runtime: []string{".codex/.tmp"}, // Native scratch work changes independently of previews.
		volatile: []string{
			".codex/logs_*.sqlite*", // Native logging updates its database and journals.
			".codex/*.sqlite-wal",   // Native databases write SQLite transaction journals.
			".codex/*.sqlite-shm",   // Native databases update SQLite shared-memory state.
		},
	},
}

var e2eOrchestratorDryRunExclusions = map[string]e2eDryRunExclusions{
	"gastown": {
		runtime: []string{
			"/lab/work/gt/.dolt-data",              // The native database continues serving agent work.
			"/lab/work/gt/daemon",                  // Native daemons update their logs independently.
			"/lab/work/gt/.runtime/doctor-fix.log", // Retain the synchronous startup doctor log's mode, as in the base snapshot.
		},
		volatile: []string{
			"/lab/work/gt/.beads/last-touched", // Native bd show/update commands record their latest issue.
		},
	},
	"gascity": {runtime: []string{
		"/lab/work/gc/.gc",   // Native controller state follows patrols and orders.
		"/lab/work/*/.beads", // Native bead stores follow agent work.
	}},
}

func e2eDryRunSnapshotExclusionArgs(t *testing.T, repoDir, orch string, frozenTmux bool) []string {
	t.Helper()
	exclusions := e2eOrchestratorDryRunExclusions[orch]
	// Clone before appending so shared declarations remain unchanged across labs.
	runtime := slices.Clone(exclusions.runtime)
	volatile := slices.Clone(exclusions.volatile)
	for _, agent := range e2eAgents(t, repoDir, orch) {
		runtime = append(runtime, e2eAgentDryRunExclusions[agent].runtime...)
		volatile = append(volatile, e2eAgentDryRunExclusions[agent].volatile...)
	}
	sort.Strings(runtime)
	sort.Strings(volatile)
	args := []string{map[bool]string{true: "frozen", false: "active"}[frozenTmux]}
	args = append(args, slices.Compact(runtime)...)
	args = append(args, "--")
	return append(args, slices.Compact(volatile)...)
}

func runE2EScriptDryRunStep(
	t *testing.T,
	stepName string,
	root *cobra.Command,
	tb *dockerTestBuf,
	state *RootState,
	stateDir, id string,
	frozenTmux bool,
	expected []string,
	args ...string,
) {
	t.Helper()
	require.NotEmpty(t, args)
	phaseStateBefore := captureE2EPhaseState(stateDir, id)
	runE2EStep(t, stepName, func(t *testing.T) {
		output := runE2EDryRunCommand(t, root, tb, state, frozenTmux, args...)
		for _, label := range expected {
			require.Contains(t, output, label)
		}
		require.Equal(t, 1, strings.Count(output, "No changes were made."))
		runE2EAssert(t, "assert:phase-markers-preserved", func(t *testing.T) {
			require.Equal(t, phaseStateBefore, captureE2EPhaseState(stateDir, id))
		})
	})
}

func captureE2EPhaseState(stateDir, id string) []bool {
	state := make([]bool, len(phases.Order))
	for i, phase := range phases.Order {
		state[i] = phases.Done(stateDir, id, phase)
	}
	return state
}

func e2eLabLiteLLMContainer(state *RootState, ref config.LabRef) string {
	proxy := state.proxyRuntime()
	return labLiteLLMComposeProject(proxy.Context, proxy.ContextID, ref.Lab) + "-litellm-1"
}

func e2eOrchestratorScope(orch, action string) string {
	return labLiteLLMSlug(orch) + "-" + action
}

func e2eAgents(t *testing.T, repoDir, orch string) []string {
	t.Helper()
	manifest, err := config.LoadOrchManifest(repoDir, orch)
	require.NoError(t, err)
	require.NotNil(t, manifest)
	return manifest.Agents
}

func runE2EInvalidModelSelections(t *testing.T, root *cobra.Command, tb *dockerTestBuf, state *RootState, id, lab, orch string) {
	t.Helper()
	prefix := "claude"
	if orch == "codex" {
		prefix = "gpt"
	}
	for _, tc := range []struct{ model, message string }{
		{prefix + "-e2e-unknown", "unknown LiteLLM model"},
		{prefix + "-e2e-retired", "is retired"},
	} {
		runE2EStep(t, "taxiway:up[--type="+orch+",--set=model="+tc.model+",rejected]", func(t *testing.T) {
			_, _, err := execDockerRoot(t, root, tb, "up", lab, "--type", orch, "--skip-auth-check", "--set", "model="+tc.model)
			runE2EAssert(t, "assert:invalid-model-rejected", func(t *testing.T) {
				require.ErrorContains(t, err, tc.message)
				require.ErrorContains(t, err, tc.model)
				if strings.Contains(tc.model, "retired") {
					require.ErrorContains(t, err, "select ")
					require.ErrorContains(t, err, "--set model=")
				}
			})
			runE2EAssert(t, "assert:lab-and-state-absent", func(t *testing.T) {
				exists, err := state.Driver.Exists(context.Background(), id)
				require.NoError(t, err)
				require.False(t, exists, "invalid selection must not create a lab")
				// The first folder holds the lab's Git copy and recordings; the second, ref.json,
				// created_at and the phase markers.
				stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
				require.NoDirExists(t, filepath.Join(stateDir, lab), "invalid selection must not write lab state")
				require.NoDirExists(t, filepath.Join(stateDir, config.LabDirOf(id)), "invalid selection must not write lab state")
			})
		})
	}
}

func runE2ECommand(t *testing.T, root *cobra.Command, tb *dockerTestBuf, args ...string) string {
	t.Helper()
	t.Logf("running: taxiway %s", strings.Join(args, " "))
	out, errOut, err := execDockerRoot(t, root, tb, args...)
	require.NoError(t, err, "taxiway %v failed\nstdout:\n%s\nstderr:\n%s", args, out, errOut)
	return out
}

func e2eCommandStepAt(contextName, command string, args ...string) string {
	name := "taxiway:" + command
	if len(args) > 0 {
		name += "[" + strings.Join(args, ",") + "]"
	}
	if contextName != "" {
		name += "@" + contextName
	}
	return name
}

func runE2EStep(t *testing.T, name string, fn func(t *testing.T)) {
	t.Helper()
	runE2ESubtest(t, name, fn)
}

func runE2EAssert(t *testing.T, name string, fn func(t *testing.T)) {
	t.Helper()
	runE2ESubtest(t, name, fn)
}

func runE2ESubtest(t *testing.T, name string, fn func(t *testing.T)) {
	t.Helper()
	if !t.Run(name, fn) {
		t.FailNow()
	}
}

// Without an answer from the lab, commands stay silent: only this shows that the
// comparison works in a real one.
func assertE2ELabHasInstalledScripts(t *testing.T, state *RootState, id string) {
	t.Helper()
	ref, ok, err := state.Driver.ReadLabRef(context.Background(), id)
	require.NoError(t, err)
	require.True(t, ok)
	d, err := driverForRef(state, ref)
	require.NoError(t, err)
	scripts, err := readLabScripts(context.Background(), d, state.RepoDir, ref, labScriptsTimeout)
	require.NoError(t, err)
	require.NotEmpty(t, scripts.inLab)
	require.Equal(t, scripts.installed, scripts.inLab)
}

func configureE2EFixtureWorkspace(t *testing.T, state *RootState, id string) {
	t.Helper()
	ref, ok, err := state.Driver.ReadLabRef(context.Background(), id)
	require.NoError(t, err)
	require.True(t, ok, "lab ref must exist for %s", id)
	ref.Workspace = &config.Workspace{
		Repo: e2eFixtureRepoURL,
	}
	require.NoError(t, state.Driver.WriteLabRef(context.Background(), id, ref))
}

func assertE2EFixtureWorkspace(t *testing.T, state *RootState, id, orch string) {
	t.Helper()
	workspace := e2eExpectations(t, orch).workspace(t)
	var stdout, stderr bytes.Buffer
	res, err := state.Driver.Exec(context.Background(), id, driver.ExecRequest{
		Workdir: "/lab",
		Argv: []string{
			"bash",
			"-lc",
			workspace.checkCommand,
		},
		Stdout: &stdout,
		Stderr: &stderr,
	})
	require.NoError(t, err)
	require.Equal(t, 0, res.ExitCode, "fixture workspace must be provisioned at %s\nstdout:\n%s\nstderr:\n%s", workspace.description, stdout.String(), stderr.String())
}

func e2eWorkspaceRef(t *testing.T, state *RootState, id string) config.LabRef {
	t.Helper()
	ref, ok, err := state.Driver.ReadLabRef(context.Background(), id)
	require.NoError(t, err)
	require.True(t, ok, "lab ref must exist for %s", id)
	require.NotNil(t, ref.Workspace)
	return ref
}

// runE2EMirrorScript runs a script in the lab, with the mirror as $1.
func runE2EMirrorScript(t *testing.T, state *RootState, id, script string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	argv := append([]string{"bash", "-ec", script, "bash", workspaceBareRepoPath(e2eWorkspaceRef(t, state, id))}, args...)
	var stdout, stderr bytes.Buffer
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: argv, Stdout: &stdout, Stderr: &stderr})
	require.NoError(t, err)
	require.Zero(t, res.ExitCode, stderr.String())
	return strings.TrimSpace(stdout.String())
}

// refreshE2EMirrorWithHook leaves a harmless hook in the mirror, as a lab can,
// then refreshes the workspace repository. The hook writes one marker where the
// host would, and another where the lab does; it returns the first one's path and
// whether the second exists.
func refreshE2EMirrorWithHook(t *testing.T, state *RootState, id string) (hostMarker string, labMarker bool) {
	t.Helper()
	const marker = "/tmp/taxiway-e2e-mirror-hook"
	hostDir := t.TempDir() // Does not exist in the lab.
	t.Cleanup(func() {
		runE2EMirrorScript(t, state, id, `rm -f "$1/hooks/reference-transaction" "$2"; git --git-dir="$1" update-ref -d refs/heads/taxiway-e2e-kept`, marker)
	})
	// The refresh brings back the source's version of a ref, so it changes at least
	// one, and keeps the lab's own branch.
	kept := runE2EMirrorScript(t, state, id, `git --git-dir="$1" update-ref refs/heads/taxiway-e2e-kept HEAD
git --git-dir="$1" rev-parse refs/heads/taxiway-e2e-kept
source="$(git --git-dir="$1" for-each-ref --count=1 --format='%(refname)' refs/taxiway/source/)"
git --git-dir="$1" update-ref -d "$source"
mkdir -p "$1/hooks"
printf '#!/bin/sh\ntouch %s\n[ ! -d "%s" ] || touch "%s/marker"\n' "$2" "$3" "$3" > "$1/hooks/reference-transaction"
chmod +x "$1/hooks/reference-transaction"`, marker, hostDir)
	ref := e2eWorkspaceRef(t, state, id)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	require.NoError(t, prepareWorkspaceRepository(ctx, state, &ref))
	require.Equal(t, kept, runE2EMirrorScript(t, state, id, `git --git-dir="$1" rev-parse --verify refs/heads/taxiway-e2e-kept`))
	seen := runE2EMirrorScript(t, state, id, `if [ -e "$2" ]; then echo yes; else echo no; fi`, marker)
	return filepath.Join(hostDir, "marker"), seen == "yes"
}

func pushE2EMirrorBranch(t *testing.T, state *RootState, id, branch string) {
	t.Helper()
	t.Cleanup(func() {
		runE2EMirrorScript(t, state, id, `git --git-dir="$1" update-ref -d "refs/heads/$2"`, branch)
	})
	runE2EMirrorScript(t, state, id, `clone="$(mktemp -d)"; trap 'rm -rf "$clone"' EXIT
git clone --quiet "file://$1" "$clone"
git -C "$clone" -c user.name=e2e -c user.email=e2e@example.invalid commit --quiet --allow-empty -m "$2"
git -C "$clone" push --quiet origin "HEAD:refs/heads/$2"`, branch)
}

// assertE2EMirrorBranchReadable reads the lab's push as the documentation says:
// from a bundle that Git in the lab writes out.
func assertE2EMirrorBranchReadable(t *testing.T, state *RootState, id, branch string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lab.bundle")
	bundle, err := os.Create(path)
	require.NoError(t, err)
	defer bundle.Close()
	var stderr bytes.Buffer
	res, err := state.Driver.Exec(context.Background(), id, driver.ExecRequest{
		Workdir: "/lab",
		Argv:    []string{"git", "--git-dir=" + workspaceBareRepoPath(e2eWorkspaceRef(t, state, id)), "bundle", "create", "-", "--all"},
		Stdout:  bundle,
		Stderr:  &stderr,
	})
	require.NoError(t, err)
	require.Zero(t, res.ExitCode, "make a bundle in the lab: %s", stderr.String())
	results := filepath.Join(t.TempDir(), "results")
	var subject string
	for _, args := range [][]string{
		{"init", "--quiet", results},
		{"-C", results, "fetch", "--quiet", "--no-tags", path, "+refs/heads/*:refs/remotes/lab/*"},
		{"-C", results, "log", "-1", "--format=%s", "refs/remotes/lab/" + branch},
	} {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
		subject = strings.TrimSpace(string(out))
	}
	require.Equal(t, branch, subject)
}

func assertE2EWorkspaceMirrorTrusted(t *testing.T, state *RootState, id string) {
	t.Helper()
	ref, ok, err := state.Driver.ReadLabRef(context.Background(), id)
	require.NoError(t, err)
	require.True(t, ok, "lab ref must exist for %s", id)
	require.NotNil(t, ref.Workspace)

	var stdout, stderr bytes.Buffer
	res, err := state.Driver.Exec(context.Background(), id, driver.ExecRequest{
		Workdir: "/lab",
		Argv:    []string{"git", "config", "--global", "--get-all", "safe.directory"},
		Stdout:  &stdout,
		Stderr:  &stderr,
	})
	require.NoError(t, err)
	require.Equal(t, 0, res.ExitCode, "read Lab Git safe directories\nstderr:\n%s", stderr.String())
	require.Contains(t, strings.Split(strings.TrimSpace(stdout.String()), "\n"), workspaceBareRepoPath(ref))
}

func assertE2EAgentsWorkspaceTrusted(t *testing.T, state *RootState, id, orch, workspacePath string) {
	t.Helper()
	agents := e2eAgents(t, state.RepoDir, orch)
	require.NotEmpty(t, agents, "orchestrator must declare its agents")
	for _, agent := range agents {
		assertE2EAgentWorkspaceTrusted(t, state, id, agent, workspacePath)
	}
}

func assertE2EAgentWorkspaceTrusted(t *testing.T, state *RootState, id, agent, workspacePath string) {
	t.Helper()
	var argv []string
	switch agent {
	case "claude-code":
		argv = []string{
			"jq", "-e", "--arg", "path", workspacePath,
			`.projects[$path].hasTrustDialogAccepted == true`,
			"/home/taxiway/.claude.json",
		}
	case "codex":
		argv = []string{
			"python3", "-c",
			`import sys, tomllib; config = tomllib.load(open(sys.argv[1], "rb")); assert config["projects"][sys.argv[2]]["trust_level"] == "trusted"`,
			"/home/taxiway/.codex/config.toml", workspacePath,
		}
	default:
		t.Fatalf("unsupported E2E workspace trust assertion for agent %q", agent)
		return
	}

	var stdout, stderr bytes.Buffer
	res, err := state.Driver.Exec(context.Background(), id, driver.ExecRequest{
		Workdir: "/lab",
		Argv:    argv,
		Stdout:  &stdout,
		Stderr:  &stderr,
	})
	require.NoError(t, err)
	require.Equal(t, 0, res.ExitCode,
		"%s must trust %s\nstdout:\n%s\nstderr:\n%s",
		agent, workspacePath, stdout.String(), stderr.String())
}

// Use published, fixed harness releases so lifecycle scenarios verify real pins.
func e2eHarnessPin(orch string) string {
	if orch == "codex" {
		return "codex-version=0.160.0"
	}
	return "claude-code-version=2.1.289"
}

func assertE2EStartedAgents(t *testing.T, state *RootState, id, orch string) {
	t.Helper()
	expectations := e2eExpectations(t, orch)
	runE2EAssert(t, "assert:agent-versions-pinned", func(t *testing.T) {
		assertE2EAgentVersions(t, state, id, orch)
	})
	runE2EAssert(t, "assert:gateway-provider-models", func(t *testing.T) {
		assertE2EGatewayModels(t, state, id, orch)
	})
	if orch == "codex" {
		runE2EAssert(t, "assert:codex-selected-model-and-permissions", func(t *testing.T) {
			assertE2ECodexModel(t, state, id)
			var stderr bytes.Buffer
			res, err := state.Driver.Exec(context.Background(), id, driver.ExecRequest{Argv: []string{"python3", "-c", `import pathlib, tomllib; c=tomllib.loads((pathlib.Path.home()/".codex/config.toml").read_text()); assert c["approval_policy"] == "never"; assert c["sandbox_mode"] == "danger-full-access"`}, Stderr: &stderr})
			require.NoError(t, err)
			require.Zero(t, res.ExitCode, "Codex autonomous contract: %s", stderr.String())
		})
	}
	if orch == "gascity" {
		runE2EAssert(t, "assert:gascity-container-supervisor", func(t *testing.T) {
			assertE2EGascityContainerSupervisor(t, state, id)
		})
	}
	runE2EAssert(t, "assert:no-orphan-zombies", func(t *testing.T) {
		assertE2ENoOrphanZombies(t, state, id)
	})
	runE2EAssert(t, "assert:lab-work-trusted", func(t *testing.T) {
		assertE2EAgentsWorkspaceTrusted(t, state, id, orch, LabWorkRoot)
	})
	runE2EAssert(t, "assert:repository-trusted", func(t *testing.T) {
		assertE2EAgentsWorkspaceTrusted(t, state, id, orch, expectations.workspace(t).repository)
	})
	if expectations.assertSessions != nil {
		runE2EAssert(t, "assert:orchestrator-sessions-healthy", func(t *testing.T) {
			expectations.assertSessions(t, state, id)
		})
	}
}

func assertE2EAgentVersions(t *testing.T, state *RootState, id, orch string) {
	t.Helper()
	agent, requested, _ := strings.Cut(e2eHarnessPin(orch), "=")
	agent = strings.TrimSuffix(agent, "-version")
	ref, ok, err := state.Driver.ReadLabRef(context.Background(), id)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, requested, ref.Settings[agent+"-version"])
	versions, err := readAgentVersions(config.StateDir(state.Flags.StateDir, state.RepoDir), id)
	require.NoError(t, err)
	require.Equal(t, requested, versions[agent].Actual)
	require.NotEmpty(t, versions[agent].Executable)
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{versions[agent].Executable, "--version"}, Stdout: &stdout, Stderr: &stderr})
	require.NoError(t, err)
	require.Zero(t, res.ExitCode, stderr.String())
	require.Contains(t, stdout.String(), requested)
	if agent == "claude-code" {
		res, err = state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"bash", "-lc", `test "$DISABLE_AUTOUPDATER" = 1`}, Stderr: &stderr})
		require.NoError(t, err)
		require.Zero(t, res.ExitCode, "ordinary guest shells must suppress pinned Claude updates: %s", stderr.String())
	}
}

// Writes the state that a person leaves after answering Claude's first-run questions,
// so that no test types into them. It proves nothing about Taxiway: the scenarios check
// the start and the responses that follow.
// Only these public flags came from a manually completed native first run.
// No account, OAuth, gateway, preferences or workspace trust is copied.
func configureE2ECompletedClaudeOnboarding(t *testing.T, state *RootState, id, orch string) {
	t.Helper()
	if orch == "codex" {
		return
	}
	{
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		repo := findRepoRoot(t)
		cmd := exec.CommandContext(ctx, "python3", "-c", `import json, pathlib, sys
sys.path.insert(0, str(pathlib.Path(sys.argv[1]) / 'tests/live'))
from taxiway_live import _write_claude_onboarding
state = json.loads((pathlib.Path(sys.argv[1]) / 'tests/fixtures/claude-onboarding.json').read_text())
assert state.get('hasCompletedOnboarding') is True
assert set(state) <= {'hasCompletedOnboarding', 'lastOnboardingVersion'}
_write_claude_onboarding(sys.argv[2], state)
		`, repo, strings.TrimPrefix(labNameFromID(id), "e2e-"+os.Getenv("TAXIWAY_CONTEXT_ID")+"-"))
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "completed onboarding fixture: %s", redactE2EDiagnosticSecrets(string(output)))
	}
}

// The expected digest is absent from the prompt, so terminal echo cannot pass.
// Only the controlled upstream computes it after receiving the real CLI request.
// native, when set, is the orchestrator's messaging command: a working
// directory followed by the argv that receives the message as last argument.
func runE2EInteractiveProbe(t *testing.T, state *RootState, id, socket, session string, native ...string) e2eInteractiveObservation {
	t.Helper()
	nonce := fmt.Sprintf("taxiway-readiness-%x", time.Now().UnixNano())
	expected := fmt.Sprintf("%x", sha256.Sum256([]byte(nonce)))
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{
		Argv: append([]string{"python3", "-c", `import hashlib, os, pathlib, subprocess, sys, time, urllib.request
tmux = ['tmux'] + (['-L', sys.argv[1]] if sys.argv[1] else [])
session, nonce, expected = sys.argv[2:5]
native = sys.argv[5:]
deadline = time.monotonic() + 80
def run(*args):
    return subprocess.check_output(tmux + list(args), text=True, timeout=5).strip()
def native_agent_running():
    root = int(run('display-message', '-p', '-t', session, '#{pane_pid}'))
    parents = {}
    for path in pathlib.Path('/proc').glob('[0-9]*/stat'):
        try:
            parents[int(path.parent.name)] = int(path.read_text().rsplit(')', 1)[1].split()[1])
        except (OSError, ValueError, IndexError):
            pass
    owned = {root}
    depths = {root: 0}
    while True:
        children = {pid for pid, parent in parents.items() if parent in owned} - owned
        if not children:
            break
        depths.update({pid: depths[parents[pid]] + 1 for pid in children})
        owned.update(children)
    agent = 'codex' if session == 'codex' else 'claude'
    for pid in sorted(owned, key=lambda pid: depths[pid], reverse=True):
        try:
            args = (pathlib.Path('/proc') / str(pid) / 'cmdline').read_bytes().split(b'\0')[:2]
            if any(agent in pathlib.Path(arg.decode()).name for arg in args if arg):
                return pid
        except (OSError, UnicodeError):
            pass
    return None
def compact(text):
    # The agents wrap a long prompt themselves, so compare without white space.
    return ''.join(text.split())
def wait_for_text(text, inside, failure):
    # A submitted prompt stays on the screen, above the sign of the empty box.
    # Look at the visible screen only: older signs in the history are no input box.
    started = time.monotonic()
    while True:
        capture = run('capture-pane', '-p', '-J', '-t', session)
        _, sign, box = capture.rpartition('›' if session == 'codex' else '❯')
        if sign and (compact(text) in compact(box)) == inside:
            return time.monotonic() - started
        if time.monotonic() - started > 20:
            print(capture[-2400:], file=sys.stderr)
            raise RuntimeError(failure if sign else 'prompt perhaps not submitted: no input box on the screen')
        time.sleep(.1)
def submit(request_nonce):
    text = 'Reply only with the SHA256 hex digest of this nonce: ' + request_nonce
    if native:
        # Use the orchestrator's documented messaging API (gt nudge, gc session
        # submit). Idle was verified above, so delivery is immediate.
        env = dict(os.environ, PATH=str(pathlib.Path.home() / '.local/bin') + ':' + os.environ['PATH'])
        subprocess.check_output(native[1:] + [text], cwd=native[0], env=env, text=True, timeout=35)
        return
    if session == 'codex':
        run('set-buffer', '-b', request_nonce, text)
        try:
            run('paste-buffer', '-p', '-b', request_nonce, '-t', session)
        finally:
            run('delete-buffer', '-b', request_nonce)
    else:
        run('send-keys', '-t', session, '-l', text)
    # An agent that still starts can read the text and Enter together, and then
    # takes Enter for a new line. So press it once the agent shows the text.
    shown = wait_for_text(text, True, 'prompt not submitted: its text did not appear in the input box; '
                                      'Enter was not pressed')
    print('prompt visible %.1f s after typing' % shown)
    # A margin: the agent can show the text just before it is ready for Enter.
    time.sleep(.3)
    run('send-keys', '-t', session, 'Enter')
    # Never press Enter again: a user would meet the same lost prompt.
    wait_for_text(text, False, 'prompt not submitted: its text is still in the input box after one Enter')
while True:
    pane = run('display-message', '-p', '-t', session, '#{pane_dead}|#{pane_current_command}')
    assert pane.split('|')[0] == '0', 'interactive agent exited before request'
    capture = run('capture-pane', '-p', '-J', '-S', '-100', '-t', session)
    blocked = ('try new model', 'use existing model', 'choose the text style',
               'choose a theme', 'select login method', 'select the login method',
               'do you trust the files', 'trust this folder')
    if any(dialog in capture.lower() for dialog in blocked):
        print(capture[-2400:], file=sys.stderr)
        raise RuntimeError('interactive startup dialog requires manual acceptance')
    if native_agent_running() and ('›' in capture or '❯' in capture) and 'esc to interrupt' not in capture.lower():
        break
    assert time.monotonic() < deadline, 'interactive agent failed to start'
    time.sleep(.2)
submit(nonce)
while time.monotonic() < deadline:
    pane = run('display-message', '-p', '-t', session, '#{pane_dead}')
    assert pane == '0', 'interactive agent exited while handling request'
    capture = run('capture-pane', '-p', '-J', '-S', '-100', '-t', session)
    if expected in capture and 'esc to interrupt' not in capture.lower():
        print('completed interactive response from controlled upstream')
        break
    time.sleep(.5)
else:
    # Fixture-only captures: bounded, no environment or credential files.
    print(run('capture-pane', '-p', '-J', '-S', '-100', '-t', session)[-2400:], file=sys.stderr)
    raise RuntimeError('no completed interactive response; inspect startup/dialog or gateway errors')
if session == 'codex':
    # A live pane and gateway are insufficient: the controlled upstream rejects
    # this unique native request, so neither echo nor an earlier answer can pass.
    pid = native_agent_running()
    assert pid, 'native agent disappeared before blocked-request check'
    proc = pathlib.Path('/proc') / str(pid)
    env = dict(entry.split(b'=', 1) for entry in (proc / 'environ').read_bytes().split(b'\0') if b'=' in entry)
    base = env[b'TAXIWAY_LITELLM_BASE_URL'].decode().rstrip('/')
    assert urllib.request.urlopen(base + '/health/liveliness', timeout=5).status == 200, 'gateway must remain healthy'
    blocked_nonce = nonce + '-blocked'
    blocked_expected = hashlib.sha256(blocked_nonce.encode()).hexdigest()
    submit(blocked_nonce)
    # The native client retries rejected streams up to five times. Let it
    # finish that bounded cycle before entering a subsequent prompt.
    blocked_deadline = time.monotonic() + 60
    while time.monotonic() < blocked_deadline:
        assert run('display-message', '-p', '-t', session, '#{pane_dead}') == '0', 'blocked pane must stay alive'
        capture = run('capture-pane', '-p', '-J', '-S', '-100', '-t', session)
        assert blocked_expected not in capture, 'rejected request unexpectedly completed'
        if 'fixture-request-blocked' in capture and 'esc to interrupt' not in capture.lower():
            print('PASS rejected-native-request has no completion with live pane and gateway')
            break
        time.sleep(.2)
    else:
        print(capture[-2400:], file=sys.stderr)
        raise RuntimeError('controlled rejection was not observed by the real client')
    resumed_nonce = nonce + 'c'
    resumed_expected = hashlib.sha256(resumed_nonce.encode()).hexdigest()
    submit(resumed_nonce)
    resumed_deadline = time.monotonic() + 30
    while time.monotonic() < resumed_deadline:
        capture = run('capture-pane', '-p', '-J', '-S', '-100', '-t', session)
        if resumed_expected in capture and 'esc to interrupt' not in capture.lower():
            print('PASS native-client completes a subsequent normal request')
            break
        time.sleep(.2)
    else:
        print(capture[-2400:], file=sys.stderr)
        raise RuntimeError('native agent did not complete the subsequent normal request')
`, socket, session, nonce, expected}, native...), Stdout: &stdout, Stderr: &stderr,
	})
	return e2eInteractiveObservation{session: session, result: res, err: err, stdout: stdout.String(), stderr: stderr.String()}
}

// Observation is separated from the native interaction so assertions never send input.
type e2eInteractiveObservation struct {
	session        string
	result         driver.ExecResult
	err            error
	stdout, stderr string
}

func assertE2EInteractiveObservation(t *testing.T, observation e2eInteractiveObservation, expectBlocked bool) {
	t.Helper()
	session, res, err := observation.session, observation.result, observation.err
	stdout, stderr := observation.stdout, observation.stderr
	require.NoError(t, err, "interactive session %s: %s", session, redactE2EDiagnosticSecrets(stderr))
	if expectBlocked {
		require.NotZero(t, res.ExitCode, "first-run dialog must reject readiness")
		require.Contains(t, stderr, "interactive startup dialog requires manual acceptance")
		return
	}
	require.Zero(t, res.ExitCode, "interactive session %s: %s", session, redactE2EDiagnosticSecrets(stderr))
	require.Contains(t, stdout, "completed interactive response")
	t.Log(strings.TrimSpace(stdout))
}

func assertE2EShellCheck(t *testing.T, root *cobra.Command, tb *dockerTestBuf, lab, orch string) {
	t.Helper()
	out := runE2ECommand(t, root, tb, "shell", lab, "--check")
	require.Contains(t, out, "Shell target ready:")
	require.Contains(t, out, orch)
}

// runE2EInteractiveShell uses the agent as a person does: taxiway shell in a terminal,
// a prompt typed key by key, the answer read on that terminal, then a detach. The
// terminal shows the response. The lab's tmux says when the agent can take the next key,
// when its turn has ended, and whether a terminal is attached.
func runE2EInteractiveShell(t *testing.T, state *RootState, id, lab, orch string) {
	t.Helper()
	nonce := fmt.Sprintf("taxiway-readiness-%x", time.Now().UnixNano())
	// The prompt does not hold the digest: only the controlled upstream computes it.
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(nonce)))
	prompt := "Reply only with the SHA256 hex digest of this nonce: " + nonce
	withoutSpace := func(text string) string { return strings.Join(strings.Fields(text), "") }
	tmux := func(argv ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var stdout bytes.Buffer
		res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: append([]string{"tmux"}, argv...), Stdout: &stdout})
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("tmux %v: exit code %d", argv, res.ExitCode)
		}
		return strings.TrimSpace(stdout.String()), err
	}
	attached := func() string {
		clients, err := tmux("display-message", "-p", "-t", orch, "#{session_attached}")
		if err != nil {
			return err.Error()
		}
		return clients
	}
	sign := "❯"
	if orch == "codex" {
		sign = "›"
	}
	// The agent wraps a long prompt itself, so the box is compared without white space.
	inputBox := func() (string, bool) {
		screen, err := tmux("capture-pane", "-p", "-J", "-t", orch)
		start := strings.LastIndex(screen, sign)
		if err != nil || start < 0 || strings.Contains(strings.ToLower(screen), "esc to interrupt") {
			return "", false
		}
		return withoutSpace(screen[start+len(sign):]), true
	}

	runE2EStep(t, "taxiway:shell[interactive]", func(t *testing.T) {
		require.Equal(t, "0", attached(), "nobody may be attached before the shell")
		terminal := startE2ETerminal(t, state, "shell", lab)
		runE2EAssert(t, "assert:terminal-attached-to-the-agent-session", func(t *testing.T) {
			terminal.waitFor(t, 30*time.Second, "taxiway shell did not attach to the session "+orch, func() bool { return attached() == "1" })
		})

		terminal.waitFor(t, 80*time.Second, "the agent shows no input box", func() bool {
			_, ready := inputBox()
			return ready
		})
		terminal.press(t, prompt)
		// An agent that still starts can read the text and Enter together, and then
		// takes Enter for a new line. Enter is pressed once: a person would not repeat it.
		terminal.waitFor(t, 20*time.Second, "the typed prompt did not appear in the input box", func() bool {
			box, ready := inputBox()
			return ready && strings.Contains(box, withoutSpace(prompt))
		})
		time.Sleep(300 * time.Millisecond)
		terminal.press(t, "\r")

		shown := func() bool { return strings.Contains(terminal.text(), digest) }
		// An agent may write only the cells that change. This tmux key draws the whole
		// screen again, so that the response comes in one piece.
		for redraws := 0; redraws < 40 && !shown(); redraws++ {
			terminal.press(t, e2eTmuxPrefix+"r")
			time.Sleep(2 * time.Second)
		}
		runE2EAssert(t, "assert:completed-response-shown-on-the-terminal", func(t *testing.T) {
			require.True(t, shown(), "the terminal does not show the controlled response\n%s", terminal.tail())
			// The text can come before the end of the turn.
			terminal.waitFor(t, 30*time.Second, "the agent shows the response but does not end its turn", func() bool {
				_, ready := inputBox()
				return ready
			})
		})

		terminal.press(t, e2eTmuxPrefix+"d")
		runE2EAssert(t, "assert:detach-ends-the-shell-and-keeps-the-session", func(t *testing.T) {
			select {
			case <-terminal.exited:
			case <-time.After(15 * time.Second):
				require.Fail(t, "taxiway shell did not end after the detach", terminal.tail())
			}
			require.NoError(t, terminal.err, terminal.tail())
			require.True(t, strings.Contains(terminal.text(), "detached (from session "+orch+")"), "tmux must say that it detached from the agent's session\n%s", terminal.tail())
			require.Equal(t, "0", attached(), "the session must still run, without a client")
		})
	})
}

// e2eTmuxPrefix is the tmux default: Taxiway's labs do not change it.
const e2eTmuxPrefix = "\x02"

// e2eTerminalEscapes matches what moves the cursor or styles the text.
var e2eTerminalEscapes = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[ -/]*[0-~])`)

// e2eTerminal is a taxiway command that runs in a terminal of its own.
type e2eTerminal struct {
	keys   io.Writer
	exited chan struct{}
	err    error // how the command ended, once exited is closed
	mu     sync.Mutex
	output bytes.Buffer
}

func startE2ETerminal(t *testing.T, state *RootState, args ...string) *e2eTerminal {
	t.Helper()
	executable, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	// Go's library opens no pseudo-terminal. Python's does, and passes on the keys, the
	// output and the exit code. The size is set before the command can read it.
	cmd := exec.CommandContext(ctx, "python3", append([]string{"-c", `import fcntl, os, pty, select, struct, sys, termios
pid, terminal = pty.fork()
if pid == 0:
    fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack('HHHH', 50, 160, 0, 0))
    os.execv(sys.argv[1], ['taxiway'] + sys.argv[2:])
sources = [terminal, 0]
while True:
    for source in select.select(sources, [], [])[0]:
        try:
            data = os.read(source, 65536)
        except OSError:  # Linux: the command closed its terminal
            data = b''
        if data:
            os.write(1 if source == terminal else terminal, data)
        elif source == terminal:
            status = os.waitpid(pid, 0)[1]
            sys.exit(os.WEXITSTATUS(status) if os.WIFEXITED(status) else 128 + os.WTERMSIG(status))
        else:
            sources.remove(0)
`, executable}, args...)...)
	cmd.Env = append(os.Environ(), e2eRunAsCLIEnv+"=1", "TERM=xterm-256color", "LAB_DRIVER="+state.Driver.Name(),
		"TAXIWAY_RUNTIME_DIR="+state.RepoDir, "TAXIWAY_LAB_STATE_DIR="+state.Flags.StateDir)
	cmd.WaitDelay = 5 * time.Second
	terminal := &e2eTerminal{exited: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = terminal, terminal
	terminal.keys, err = cmd.StdinPipe()
	require.NoError(t, err)
	t.Logf("running in a terminal: taxiway %s", strings.Join(args, " "))
	require.NoError(t, cmd.Start())
	go func() {
		terminal.err = cmd.Wait()
		close(terminal.exited)
	}()
	t.Cleanup(func() {
		cancel()
		<-terminal.exited
	})
	return terminal
}

func (e *e2eTerminal) Write(data []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.output.Write(data)
}

// text returns what the terminal received, without the escape sequences.
func (e *e2eTerminal) text() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e2eTerminalEscapes.ReplaceAllString(e.output.String(), "")
}

// tail returns the end of the redacted text, for a failure message.
func (e *e2eTerminal) tail() string {
	text := redactE2EDiagnosticSecrets(e.text())
	return text[max(0, len(text)-2400):]
}

// press sends keys at the pace of a fast typist: tmux and Codex take faster input for
// a paste, in which a prefix key or Enter has another meaning.
func (e *e2eTerminal) press(t *testing.T, keys string) {
	t.Helper()
	for _, key := range keys {
		_, err := io.WriteString(e.keys, string(key))
		require.NoError(t, err, e.tail())
		time.Sleep(20 * time.Millisecond)
	}
}

func (e *e2eTerminal) waitFor(t *testing.T, timeout time.Duration, failure string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); !done(); time.Sleep(200 * time.Millisecond) {
		select {
		case <-e.exited:
			require.Fail(t, failure+": the command ended", "%v\n%s", e.err, e.tail())
		default:
		}
		require.True(t, time.Now().Before(deadline), "%s\n%s", failure, e.tail())
	}
}

func assertE2EClaudeCodeSession(t *testing.T, state *RootState, id string) {
	t.Helper()
	assertE2EClaudeEnvironment(t, state, id, "", "claude-code")
}

// Inspect the actual Claude process, not the tmux server or its launching shell.
// Shared by standalone sessions, Gastown/Gas City roles, and their handoffs.
func assertE2EClaudeEnvironment(t *testing.T, state *RootState, id, socket, session string) {
	t.Helper()
	ref, ok, err := state.Driver.ReadLabRef(context.Background(), id)
	require.NoError(t, err)
	require.True(t, ok)
	expected, err := json.Marshal(map[string]any{
		"model":           e2eExpectations(t, ref.Orch).model,
		"harness_version": ref.Settings["claude-code-version"],
		"models":          e2eGatewayModelNames(t, ref.Orch),
		"aliases":         e2eClaudeModelAliases(t),
	})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{
		Argv: []string{"python3", "-c", `import json, pathlib, subprocess, sys, time
tmux = ['tmux'] + (['-L', sys.argv[1]] if sys.argv[1] else [])
deadline = time.monotonic() + 30
while True:
    pane = subprocess.check_output(tmux + ['display-message', '-p', '-t', sys.argv[2],
        '#{pane_pid}|#{pane_dead}|#{pane_current_command}'], text=True).strip().split('|')
    assert len(pane) == 3 and pane[1] == '0', 'Claude pane must be alive'
    if pane[2] in ('claude', 'node'):
        break
    assert time.monotonic() < deadline, 'pane did not start Claude'
    time.sleep(0.2)
args = (pathlib.Path('/proc') / pane[0] / 'cmdline').read_bytes().split(b'\0')
assert b'--dangerously-skip-permissions' in args, 'Claude lost autonomous permission contract'
if sys.argv[4] == 'file':
    # Gas City writes the setting to a --settings file it owns.
    settings = [args[i + 1] for i, arg in enumerate(args[:-1]) if arg == b'--settings']
    assert any(json.loads(pathlib.Path(value.decode()).read_text()).get('skipDangerousModePermissionPrompt') is True
               for value in settings), 'Claude must skip the bypass startup warning'
else:
    assert b'{"skipDangerousModePermissionPrompt":true}' in args, 'Claude must skip the bypass startup warning'
env = dict(entry.split(b'=', 1) for entry in (pathlib.Path('/proc') / pane[0] / 'environ').read_bytes().split(b'\0') if b'=' in entry)
assert env.get(b'ENABLE_TOOL_SEARCH') == b'true', 'Claude lost tool search default'
assert env.get(b'ENABLE_CLAUDEAI_MCP_SERVERS') == b'false', 'Claude must disable connector import by default'
expected = json.loads(sys.argv[3])
if expected.get('harness_version') not in ('', None, 'latest'):
    assert env.get(b'DISABLE_AUTOUPDATER') == b'1', 'pinned Claude process lost update suppression'
args = (pathlib.Path('/proc') / pane[0] / 'cmdline').read_bytes().split(b'\0')
assert b'--model' in args, 'Claude lost explicit model argument'
assert args[args.index(b'--model')+1].decode() == expected['model'], 'Claude changed principal model'
for alias, model in expected['aliases'].items():
    key = ('ANTHROPIC_DEFAULT_'+alias.upper()+'_MODEL').encode()
    assert env.get(key) == model.encode(), 'Claude lost '+alias+' alias'
models = json.loads(env.get(b'TAXIWAY_CLAUDE_AVAILABLE_MODELS', b'null'))
assert isinstance(models, list) and sorted(models) == sorted(expected['models']), 'Claude process lost provider model catalog'
policy = json.loads(pathlib.Path('/etc/claude-code/managed-settings.json').read_text())
assert sorted(policy['availableModels']) == sorted(expected['models']), 'Claude managed model catalog differs from gateway'
assert policy['enforceAvailableModels'] is True, 'Claude model policy is not enforced'
assert policy['availableModelsMatch'] == 'exact', 'Claude model policy must match exact IDs'
`, socket, session, string(expected), map[bool]string{true: "file", false: "inline"}[e2eExpectations(t, ref.Orch).settingsFile]},
		Stderr: &stderr,
	})
	require.NoError(t, err, "Claude model/MCP environment in %s: %s", session, stderr.String())
	require.Equal(t, 0, res.ExitCode, "Claude model/MCP environment in %s: %s", session, stderr.String())
}

// Read the catalog from the tested source tree, not the generated lab config.
// This keeps expectations independent of the gateway's selection/rendering code.
func e2eSourceModelCatalog(t *testing.T) modelcatalog.Catalog {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(findRepoRoot(t), "infra", "gateway", "litellm", "models.yaml"))
	require.NoError(t, err)
	catalog, err := modelcatalog.Parse(data)
	require.NoError(t, err)
	return catalog
}

func e2eModelProvider(orch string) string {
	if orch == "codex" {
		return "chatgpt"
	}
	return "anthropic"
}

// Subtests retain their parent scenario name. Prepare/run covers manifest
// defaults; up and phase-by-phase cover explicit deprecated selections.
func e2eUsesManifestDefault(t *testing.T) bool {
	return strings.HasSuffix(strings.SplitN(t.Name(), "/", 2)[0], "_PrepareRun")
}

func e2ePrincipalModel(t *testing.T, orch string) string {
	t.Helper()
	manifest, err := config.LoadOrchManifest(findRepoRoot(t), orch)
	require.NoError(t, err)
	require.NotNil(t, manifest)
	var defaultModel string
	for _, setting := range manifest.Settings {
		if setting.Name == "model" {
			defaultModel = setting.Default
		}
	}
	require.NotEmpty(t, defaultModel, "orchestrator must declare its default model")
	catalog := e2eSourceModelCatalog(t)
	foundDefault := false
	var alternative string
	aliases := catalog.Defaults[e2eModelProvider(orch)]
	for _, model := range catalog.Models {
		if model.Provider != e2eModelProvider(orch) {
			continue
		}
		if model.Name == defaultModel {
			require.NotEqual(t, "retired", model.StatusAt(modelNow()), "shipped default must remain usable")
			foundDefault = true
		} else if (alternative == "" || model.Name < alternative) && model.StatusAt(modelNow()) == "active" {
			isAlias := false
			for _, name := range aliases {
				isAlias = isAlias || model.Name == name
			}
			if isAlias {
				continue
			}
			alternative = model.Name
		}
	}
	require.True(t, foundDefault, "shipped default must be in the provider catalog")
	if e2eUsesManifestDefault(t) {
		return defaultModel
	}
	require.NotEmpty(t, alternative, "need a provider-compatible alternative to prove explicit selection")
	return alternative
}

func e2eClaudeModelAliases(t *testing.T) map[string]string {
	t.Helper()
	aliases := e2eSourceModelCatalog(t).Defaults["anthropic"]
	for _, alias := range []string{"opus", "sonnet", "haiku"} {
		require.NotEmpty(t, aliases[alias], "Claude tier alias %s must be defined", alias)
	}
	return aliases
}

func e2eGatewayModelNames(t *testing.T, orch string) []string {
	t.Helper()
	catalog := e2eSourceModelCatalog(t)
	names := []string{e2ePrincipalModel(t, orch)}
	aliases := catalog.Defaults[e2eModelProvider(orch)]
	for _, model := range catalog.Models {
		if model.Provider != e2eModelProvider(orch) || model.Name == names[0] {
			continue
		}
		include := model.StatusAt(modelNow()) == "active"
		for _, name := range aliases {
			include = include || model.Name == name
		}
		if include {
			names = append(names, model.Name)
		}
	}
	require.Greater(t, len(names), 1, "gateway must expose models beyond the principal")
	return names
}

func assertE2ECodexModel(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{
		Argv: []string{"python3", "-c", `import os, pathlib, subprocess, sys, time, tomllib
assert (pathlib.Path('/proc/self/task')/str(os.getpid())/'children').exists(), 'Codex process inspection requires Linux CONFIG_PROC_CHILDREN'
config = tomllib.loads((pathlib.Path.home()/'.codex/config.toml').read_text())
assert config['model'] == sys.argv[1], 'Codex changed principal model'
assert config['model_provider'] == 'taxiway-litellm', 'Codex bypassed gateway provider'
provider = config['model_providers']['taxiway-litellm']
assert provider['wire_api'] == 'responses', 'Codex must use Responses API'
assert provider['requires_openai_auth'] is False, 'Codex lab must not carry provider auth'
deadline = time.monotonic()+30
while True:
    pane = subprocess.check_output(['tmux','display-message','-p','-t','codex','#{pane_pid}|#{pane_dead}'], text=True).strip().split('|')
    assert len(pane) == 2 and pane[1] == '0', 'Codex pane must be alive'
    candidates = [int(pane[0])]
    for pid in candidates:
        proc = pathlib.Path('/proc')/str(pid)
        try:
            args = (proc/'cmdline').read_bytes().split(b'\0')
        except FileNotFoundError:
            continue
        if any(pathlib.PurePath(a.decode(errors='replace')).name == 'codex' for a in args):
            try:
                env = dict(e.split(b'=',1) for e in (proc/'environ').read_bytes().split(b'\0') if b'=' in e)
            except FileNotFoundError:
                continue
            assert provider['base_url'] == env[b'TAXIWAY_LITELLM_BASE_URL'].decode().rstrip('/')+'/v1', 'Codex process lost gateway URL'
            assert env.get(b'TAXIWAY_LITELLM_API_KEY'), 'Codex process lost gateway key'
            sys.exit(0)
        children = proc/'task'/str(pid)/'children'
        try:
            candidates.extend(map(int, children.read_text().split()))
        except FileNotFoundError:
            pass
    assert time.monotonic() < deadline, 'Codex process did not start'
    time.sleep(0.2)
`, e2eExpectations(t, "codex").model},
		Stderr: &stderr,
	})
	require.NoError(t, err, "Codex process inspection: %s", stderr.String())
	require.Equal(t, 0, res.ExitCode, "Codex model configuration: %s", stderr.String())
}

func assertE2EGastownSessions(t *testing.T, state *RootState, id string) {
	t.Helper()
	{
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		run := func(allowCheckFailure bool, argv ...string) string {
			var stdout, stderr bytes.Buffer
			// Docker Exec does not load a shell profile. Match the Gastown
			// scripts' PATH so gt and its user-local dependencies are available.
			command := append([]string{"bash", "-c", `export PATH="$HOME/.local/bin:$PATH"; exec "$@"`, "gastown-e2e"}, argv...)
			res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{
				Workdir: "/lab/work/gt", Argv: command,
				Stdout: &stdout, Stderr: &stderr,
			})
			require.NoError(t, err, "%v: %s\n%s", argv, stdout.String(), stderr.String())
			if allowCheckFailure {
				// Doctor may fail unrelated checks; inspect its zombie check below.
				return stdout.String() + "\n" + stderr.String()
			}
			require.Equal(t, 0, res.ExitCode, "%v: %s\n%s", argv, stdout.String(), stderr.String())
			return stdout.String()
		}

		type agentStatus struct {
			Session string `json:"session"`
			Role    string `json:"role"`
			Running bool   `json:"running"`
		}
		var status struct {
			Agents []agentStatus `json:"agents"`
			Rigs   []struct {
				Agents []agentStatus `json:"agents"`
			} `json:"rigs"`
			Tmux struct {
				Socket string `json:"socket"`
			} `json:"tmux"`
		}
		statusJSON := run(false, "gt", "status", "--json")
		require.NoError(t, json.Unmarshal([]byte(statusJSON), &status), "gt status: %s", statusJSON)
		require.NotEmpty(t, status.Tmux.Socket, "Gastown must identify its tmux socket")
		sessions := strings.Fields(run(false, "tmux", "-L", status.Tmux.Socket, "list-sessions", "-F", "#{session_name}"))
		startup := run(false, "cat", "/lab/work/gt/.runtime/doctor-fix.log")
		doctor := run(true, "gt", "doctor") // Never --fix: this check must not repair the Lab.

		zombies := regexp.MustCompile(`Found [1-9][0-9]* zombie session`)
		healthy := regexp.MustCompile(`All [1-9][0-9]* Gas Town sessions have running Claude processes`)
		for _, check := range []struct{ phase, output string }{{"startup", startup}, {"doctor", doctor}} {
			var lines []string
			for _, line := range strings.FieldsFunc(check.output, func(r rune) bool { return r == '\n' || r == '\r' }) {
				if strings.Contains(line, "zombie-sessions") {
					lines = append(lines, line)
				}
			}
			result := strings.Join(lines, "\n")
			// Preserve the initial finding even when startup doctor later says "fixed".
			require.False(t, zombies.MatchString(result), "%s: %s", check.phase, result)
			require.True(t, strings.Contains(result, "No zombie sessions found") || healthy.MatchString(result),
				"%s: missing or unsuccessful zombie check: %s", check.phase, result)
		}

		agents := status.Agents
		for _, rig := range status.Rigs {
			agents = append(agents, rig.Agents...)
		}
		present := make(map[string]bool, len(sessions))
		for _, session := range sessions {
			present[session] = true
		}
		require.True(t, present["hq-mayor"], "persistent Mayor session must exist")
		require.True(t, present["hq-deacon"], "persistent Deacon session must exist")
		checked := 0
		for _, agent := range agents {
			// Boot/dogs can finish normally; absent idle agents are not required.
			if !present[agent.Session] || agent.Role == "boot" || agent.Role == "dog" {
				continue
			}
			checked++
			require.True(t, agent.Running, "Present session %s is not recognized as running by Gastown", agent.Session)
			assertE2EClaudeEnvironment(t, state, id, status.Tmux.Socket, agent.Session)
			workspace := strings.TrimSpace(run(false, "tmux", "-L", status.Tmux.Socket,
				"display-message", "-p", "-t", agent.Session, "#{pane_current_path}"))
			assertE2EAgentWorkspaceTrusted(t, state, id, "claude-code", workspace)
		}
		require.Positive(t, checked, "No persistent agent session was checked")
	}
}

func runE2EGastownReadinessActions(t *testing.T, state *RootState, id, stage string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	run := func(t *testing.T, _ bool, argv ...string) string {
		var stdout, stderr bytes.Buffer
		command := append([]string{"bash", "-c", `export PATH="$HOME/.local/bin:$PATH"; exec "$@"`, "gastown-e2e"}, argv...)
		res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Workdir: "/lab/work/gt", Argv: command, Stdout: &stdout, Stderr: &stderr})
		require.NoError(t, err)
		require.Zero(t, res.ExitCode, "%v: %s", argv, redactE2EDiagnosticSecrets(stderr.String()))
		return stdout.String()
	}
	type agentStatus struct {
		Session string `json:"session"`
		Role    string `json:"role"`
	}
	var status struct {
		Agents []agentStatus `json:"agents"`
		Rigs   []struct {
			Agents []agentStatus `json:"agents"`
		} `json:"rigs"`
		Tmux struct {
			Socket string `json:"socket"`
		} `json:"tmux"`
	}
	require.NoError(t, json.Unmarshal([]byte(run(t, false, "gt", "status", "--json")), &status))
	present := map[string]bool{}
	for _, session := range strings.Fields(run(t, false, "tmux", "-L", status.Tmux.Socket, "list-sessions", "-F", "#{session_name}")) {
		present[session] = true
	}
	agents := status.Agents
	for _, rig := range status.Rigs {
		agents = append(agents, rig.Agents...)
	}
	for _, agent := range agents {
		if !present[agent.Session] || agent.Role == "boot" || agent.Role == "dog" {
			continue
		}
		runE2EStep(t, "agent:send[controlled-readiness-probe,"+agent.Session+"]@"+stage, func(t *testing.T) {
			// Gastown v1.2.1 documents gt nudge as its native messaging API.
			// Custom agent presets have no wait-idle prompt detector, so use
			// documented direct delivery instead of queueing.
			observation := runE2EInteractiveProbe(t, state, id, status.Tmux.Socket, agent.Session, e2eGastownNudge(agent.Session)...)
			runE2EAssert(t, "assert:interactive-response-completed", func(t *testing.T) {
				assertE2EInteractiveObservation(t, observation, false)
			})
		})
	}

	var newSession string
	runE2EStep(t, "gt:crew[add,start,fresh-workspace]@"+stage, func(t *testing.T) {

		// Exercise the adapter's normal launcher in a directory created after
		// startup. Trust at install time cannot accidentally satisfy this case.
		crew := fmt.Sprintf("readiness%x", time.Now().UnixNano())
		run(t, false, "gt", "crew", "add", crew, "--rig", "e2e_fixture")
		run(t, false, "gt", "crew", "start", "e2e_fixture", crew)
		newSessions := strings.Fields(run(t, false, "tmux", "-L", status.Tmux.Socket, "list-sessions", "-F", "#{session_name}"))
		for _, session := range newSessions {
			if strings.HasSuffix(session, "-crew-"+crew) {
				newSession = session
				break
			}
		}
		runE2EAssert(t, "assert:fresh-crew-configured-and-trusted", func(t *testing.T) {
			require.NotEmpty(t, newSession, "new crew must start an actual agent session")
			assertE2EClaudeEnvironment(t, state, id, status.Tmux.Socket, newSession)
			assertE2EAgentWorkspaceTrusted(t, state, id, "claude-code", "/lab/work/gt/e2e_fixture/crew/"+crew)
		})
	})
	runE2EStep(t, "agent:send[fresh-crew-readiness-probe]@"+stage, func(t *testing.T) {
		observation := runE2EInteractiveProbe(t, state, id, status.Tmux.Socket, newSession, e2eGastownNudge(newSession)...)
		runE2EAssert(t, "assert:interactive-response-completed", func(t *testing.T) {
			assertE2EInteractiveObservation(t, observation, false)
		})
	})
}

func e2eGastownNudge(session string) []string {
	return []string{"/lab/work/gt", "gt", "nudge", session, "--mode=immediate", "--message"}
}

// Exercise Gastown's real respawn path, not a Lab down/up. The command is
// directed at a session without attaching a client or asking Claude to act.
func runE2EGastownHandoff(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	run := func(t *testing.T, argv ...string) string {
		var stdout, stderr bytes.Buffer
		command := append([]string{"bash", "-c", `export PATH="$HOME/.local/bin:$PATH"; exec "$@"`, "gastown-e2e"}, argv...)
		res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{
			Workdir: "/lab/work/gt", Argv: command, Stdout: &stdout, Stderr: &stderr,
		})
		require.NoError(t, err, "%v: %s", argv, stderr.String())
		require.Equal(t, 0, res.ExitCode, "%v: %s\n%s", argv, stdout.String(), stderr.String())
		return strings.TrimSpace(stdout.String())
	}
	var status struct {
		Tmux struct {
			Socket string `json:"socket"`
		} `json:"tmux"`
	}
	require.NoError(t, json.Unmarshal([]byte(run(t, "gt", "status", "--json")), &status))
	require.NotEmpty(t, status.Tmux.Socket)
	// Exercise the installed CLI from Deacon's own pane context. A named
	// self-target must hook work without injecting a notification into Claude.
	runE2EStep(t, "gt:sling[mol-deacon-patrol,deacon]", func(t *testing.T) {
		deaconPane := run(t, "tmux", "-L", status.Tmux.Socket, "display-message", "-p", "-t", "hq-deacon", "#{pane_id}")
		sling := run(t, "env", "GT_ROLE=deacon", "TMUX_PANE="+deaconPane,
			"gt", "sling", "mol-deacon-patrol", "deacon")
		runE2EAssert(t, "assert:self-sling-hooked-without-notification", func(t *testing.T) {
			require.Contains(t, sling, "Self-sling: work hooked, will process on next turn")
			// Resolve hook status from the target's workspace so phase-by-phase labs
			// query the same Beads database that sling used for the town-level role.
			hook := run(t, "bash", "-c", "cd /lab/work/gt/deacon && gt hook status --json")
			require.Contains(t, hook, "mol-deacon-patrol", "self-sling must attach real patrol work")
		})
	})
	// Initiate from Mayor (no patrol cooldown): repeat remote refinery handoff,
	// then exercise Mayor's self-handoff through the same restart builder.
	for attempt, target := range []string{"ef-refinery", "ef-refinery", "hq-mayor"} {
		runE2EStep(t, fmt.Sprintf("gt:handoff[%s,attempt=%d]", target, attempt+1), func(t *testing.T) {
			before := run(t, "tmux", "-L", status.Tmux.Socket, "display-message", "-p", "-t", target, "#{pane_pid}")
			role := "e2e_fixture/refinery"
			if target == "hq-mayor" {
				role = "mayor"
			}
			// Handoff requires a tmux caller context. run-shell supplies TMUX but
			// not TMUX_PANE; expand the target pane ID explicitly. No client attach.
			run(t, "tmux", "-L", status.Tmux.Socket, "run-shell", "-b", "-t", "hq-mayor",
				`cd /lab/work/gt && export PATH="$HOME/.local/bin:$PATH" GT_ROLE=mayor TMUX_PANE='#{pane_id}'; gt handoff `+role+` --watch=false --yes --no-git-check`)
			deadline := time.Now().Add(45 * time.Second)
			var pane string
			for time.Now().Before(deadline) {
				pane = run(t, "tmux", "-L", status.Tmux.Socket, "display-message", "-p", "-t", target,
					"#{pane_pid}|#{pane_dead}|#{pane_current_command}")
				parts := strings.Split(pane, "|")
				if len(parts) == 3 && parts[0] != before && parts[1] == "0" && (parts[2] == "claude" || parts[2] == "node") {
					break
				}
				time.Sleep(time.Second)
			}
			runE2EAssert(t, "assert:replacement-process-model-and-gateway-preserved", func(t *testing.T) {
				parts := strings.Split(pane, "|")
				require.Len(t, parts, 3, "handoff %s: %s", target, pane)
				require.NotEqual(t, before, parts[0], "handoff must replace %s", target)
				require.Equal(t, "0", parts[1], "replacement %s must be alive", target)
				require.Contains(t, []string{"claude", "node"}, parts[2], "replacement %s must execute Claude", target)
				// Compare in the guest without printing credentials in test output.
				run(t, "python3", "-c", `import json, pathlib, sys
p = pathlib.Path('/proc') / sys.argv[1]
env = dict(entry.split(b'=', 1) for entry in (p / 'environ').read_bytes().split(b'\0') if b'=' in entry)
agent = json.loads(pathlib.Path('/lab/work/gt/settings/agents.json').read_text())['agents']['claude-code-litellm']
for key in ('ANTHROPIC_BASE_URL', 'ANTHROPIC_CUSTOM_HEADERS'):
    assert env.get(key.encode()) == agent['env'][key].encode(), 'handoff lost gateway configuration'
args = (p / 'cmdline').read_bytes().split(b'\0')
assert b'--model' in args, 'handoff lost model selection'
assert args[args.index(b'--model') + 1] == sys.argv[2].encode(), 'handoff changed model'
`, parts[0], e2eExpectations(t, "gastown").model)
				assertE2EClaudeEnvironment(t, state, id, status.Tmux.Socket, target)
				if target == "hq-mayor" {
					assertE2EGastownSessions(t, state, id)
				}
			})
		})
	}
}

// Docker labs are container guests: an init reaps orphans as PID 1 and no
// systemd user manager is faked. The guest kind phase scripts receive is
// observed through the bootstrap preview (`Guest environment: container`).
func assertE2EContainerGuest(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"bash", "-c", `set -u
test "$(cat /proc/1/comm)" = docker-init || { echo "PID 1 is $(cat /proc/1/comm)" >&2; exit 1; }
if out=$(systemctl --user show-environment 2>/dev/null); then echo "systemctl --user pretends a user manager exists" >&2; exit 1; fi
test -z "$out" || { echo "systemctl --user wrote to stdout" >&2; exit 1; }`}, Stdout: &stdout, Stderr: &stderr})
	require.NoError(t, err)
	require.Zero(t, res.ExitCode, "container guest contract: %s", stderr.String())
}

// The init of a container guest must reap the orphans, which are the processes
// reparented to it, of the services that stop and start again in the lab. Zombies of
// live parents are their parents' to reap.
func assertE2ENoOrphanZombies(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"python3", "-c", `import pathlib, time
deadline = time.monotonic() + 5
while True:
    orphans = []
    for stat in pathlib.Path('/proc').glob('[0-9]*/stat'):
        try:
            name, fields = stat.read_text().rsplit(')', 1)
        except OSError:
            continue
        if fields.split()[:2] == ['Z', '1']:
            orphans.append(name + ')')
    if not orphans:
        break
    assert time.monotonic() < deadline, 'the init left orphan zombies: %s' % orphans
    time.sleep(0.5)
`}, Stderr: &stderr})
	require.NoError(t, err)
	require.Zero(t, res.ExitCode, "%s", stderr.String())
}

// In a container guest, Gas City's supervisor is the detached canonical loop
// reparented to the init, and no systemd unit is installed.
func assertE2EGascityContainerSupervisor(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	runE2EGascity(t, ctx, state, id, "python3", "-c", `import pathlib
def processes():
    rows = []
    for stat in pathlib.Path('/proc').glob('[0-9]*/stat'):
        try:
            fields = stat.read_text().rsplit(')', 1)[1].split()
            args = (stat.parent / 'cmdline').read_bytes().split(b'\0')
        except OSError:
            continue
        rows.append((int(stat.parent.name), int(fields[1]), fields[0], [a.decode(errors='replace') for a in args if a]))
    return rows
supervisors = [(pid, ppid) for pid, ppid, state, args in processes()
               if args[1:3] == ['supervisor', 'run'] and args[0].endswith('/gc')]
assert len(supervisors) == 1, 'expected one gc supervisor run process, got %s' % supervisors
assert supervisors[0][1] == 1, 'supervisor must be detached under the init, parent %d' % supervisors[0][1]
for unit_dir in ('.local/share/systemd/user', '.config/systemd/user'):
    units = list((pathlib.Path.home() / unit_dir).glob('gascity*'))
    assert not units, 'container guest must not install a Gas City unit: %s' % units
`)
}

// Without it, services that ended before reset would pass for services that reset
// stopped. Agents also work in the HQ, so the daemon and the database are named.
func assertE2EGastownServicesRunning(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, service := range []string{"^[^ ]*gt daemon run", "^[^ ]*dolt sql-server"} {
		res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"pgrep", "-f", service}})
		require.NoError(t, err)
		require.Zero(t, res.ExitCode, "Gas Town must run %q before reset", service)
	}
}

// assertE2EGastownStopped requires Taxiway's sessions to be closed and no process to
// work in the HQ, deleted or not. gt down keeps the town's tmux server on purpose.
func assertE2EGastownStopped(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"bash", "-c", `
left=0
for session in feed dashboard gastown; do
  if tmux has-session -t "=$session" 2>/dev/null; then echo "session $session"; left=1; fi
done
for proc in /proc/[0-9]*; do
  cwd="$(readlink "$proc/cwd" 2>/dev/null)" || continue
  case "$cwd" in
    /lab/work/gt|"/lab/work/gt (deleted)"|/lab/work/gt/*) ;;
    *) continue ;;
  esac
  name="$(cat "$proc/comm" 2>/dev/null)" || continue
  case "$name" in tmux*) continue ;; esac
  echo "process ${proc##*/} $name ($cwd)"; left=1
done
exit "$left"`}, Stdout: &stdout, Stderr: &stderr})
	require.NoError(t, err)
	require.Zero(t, res.ExitCode, "Gas Town still runs:\n%s%s", stdout.String(), stderr.String())
}

// Without it, a client that ended before reset would pass for one that reset stopped.
func assertE2EProcessInWorkspace(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"bash", "-c",
		`for p in /proc/[0-9]*; do case "$(readlink "$p/cwd" 2>/dev/null)" in "/lab/work"*"(deleted)") ;; "/lab/work"*) exit 0 ;; esac; done; exit 1`}, Stderr: &stderr})
	require.NoError(t, err)
	require.Zero(t, res.ExitCode, "no process works in /lab/work before reset: %s", stderr.String())
}

// The client alone would hide that reset had no background server to stop.
func assertE2ECodexServerRunning(t *testing.T, state *RootState, id string) {
	t.Helper()
	assertE2EProcessInWorkspace(t, state, id)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"pgrep", "-f", "[c]odex app-server.*managed-daemon"}})
	require.NoError(t, err)
	require.Zero(t, res.ExitCode, "the Codex background server does not run before reset")
}

// The native client worked in /lab/work, which reset cleared.
func assertE2ENoProcessInDeletedDirectory(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"bash", "-c",
		`for p in /proc/[0-9]*; do d="$(readlink "$p/cwd" 2>/dev/null)" || continue; case "$d" in "/lab/work"*"(deleted)") echo "${p#/proc/} $d"; found=1 ;; esac; done; [ -z "${found:-}" ]`}, Stdout: &stdout, Stderr: &stderr})
	require.NoError(t, err)
	require.Zero(t, res.ExitCode, "processes still running in a deleted directory after reset: %s%s", stdout.String(), stderr.String())
}

// A shell alone works in /lab/work too, so the supervisor and the city's tmux server are named.
func assertE2EGascityRunning(t *testing.T, state *RootState, id string) {
	t.Helper()
	assertE2EProcessInWorkspace(t, state, id)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, argv := range [][]string{{"pgrep", "-f", "^[^ ]*gc supervisor run"}, {"tmux", "-L", e2eGascitySocket, "list-sessions"}} {
		res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: argv})
		require.NoError(t, err)
		require.Zero(t, res.ExitCode, "Gas City must run before reset: %v found nothing", argv)
	}
}

// After reset, the stop hook left no Gas City supervisor, deferred-nudge poller,
// tmux server of the city or process in the deleted workspace.
func assertE2EGascityStopped(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"bash", "-c",
		`! pgrep -lf '^[^ ]*gc (supervisor run|nudge poll)' && ! { tmux -L ` + e2eGascitySocket + ` list-sessions 2>/dev/null && echo "the city's tmux server"; }`}, Stdout: &stdout, Stderr: &stderr})
	require.NoError(t, err)
	require.Zero(t, res.ExitCode, "Gas City processes still running after reset: %s", stdout.String())
	assertE2ENoProcessInDeletedDirectory(t, state, id)
}

// assertE2EGascityNoAgentHeld follows several restarts in a few minutes, two of them in
// the recording scenario. Gas City takes agents cut off with their lab for failed ones,
// and after three such restarts holds them asleep for five minutes.
func assertE2EGascityNoAgentHeld(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	require.NotContains(t, runE2EGascity(t, ctx, state, id, "gc", "session", "list"), "context-churn")
}

// Gas City names its tmux socket after the city directory (/lab/work/gc).
const (
	e2eGascityCityDir = "/lab/work/gc"
	e2eGascitySocket  = "gc"
	e2eGascityRepo    = "/lab/work/e2e-fixture"
)

type e2eGascitySession struct {
	ID          string `json:"id"`
	Template    string `json:"template"`
	State       string `json:"state"`
	SessionName string `json:"session_name"`
	WorkDir     string `json:"work_dir"`
}

func runE2EGascity(t *testing.T, ctx context.Context, state *RootState, id string, argv ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	// Docker Exec does not load a shell profile: match the adapter's PATH.
	command := append([]string{"bash", "-c", `export PATH="$HOME/.local/bin:$PATH"; exec "$@"`, "gascity-e2e"}, argv...)
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Workdir: e2eGascityCityDir, Argv: command, Stdout: &stdout, Stderr: &stderr})
	require.NoError(t, err, "%v", argv)
	require.Zero(t, res.ExitCode, "%v: %s", argv, redactE2EDiagnosticSecrets(stderr.String()))
	return stdout.String()
}

// Active agent sessions with a live pane. Boot and dogs finish normally, so
// only persistent roles and explicitly created sessions are returned.
func e2eGascityAgentSessions(t *testing.T, ctx context.Context, state *RootState, id string) []e2eGascitySession {
	t.Helper()
	var list struct {
		Sessions []e2eGascitySession `json:"sessions"`
	}
	output := runE2EGascity(t, ctx, state, id, "gc", "session", "list", "--json")
	require.NoError(t, json.Unmarshal([]byte(output), &list), "gc session list: %s", output)
	present := map[string]bool{}
	for _, name := range strings.Fields(runE2EGascity(t, ctx, state, id, "tmux", "-L", e2eGascitySocket, "list-sessions", "-F", "#{session_name}")) {
		present[name] = true
	}
	var sessions []e2eGascitySession
	for _, session := range list.Sessions {
		if session.State != "active" || !present[session.SessionName] ||
			strings.HasSuffix(session.Template, ".boot") || strings.HasSuffix(session.Template, ".dog") {
			continue
		}
		sessions = append(sessions, session)
	}
	return sessions
}

// The Taxiway-managed configuration routes every session through the lab
// gateway with the selected effort: compare the Claude process with the
// managed Lab configuration in the guest, without printing credentials.
func assertE2EGascityLaunch(t *testing.T, state *RootState, id, session string) {
	t.Helper()
	ref, ok, err := state.Driver.ReadLabRef(context.Background(), id)
	require.NoError(t, err)
	require.True(t, ok)
	effort := ref.Settings["effort"]
	if effort == "" {
		effort = "max" // Manifest default, Gas City's own default.
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	runE2EGascity(t, ctx, state, id, "python3", "-c", `import pathlib, shlex, subprocess, sys, tomllib
pid = subprocess.check_output(['tmux', '-L', sys.argv[1], 'display-message', '-p', '-t', sys.argv[2], '#{pane_pid}'], text=True).strip()
env = dict(e.split(b'=', 1) for e in (pathlib.Path('/proc') / pid / 'environ').read_bytes().split(b'\0') if b'=' in e)
lab = {}
for line in (pathlib.Path.home() / '.config/taxiway/env').read_text().splitlines():
    if '=' in line and not line.lstrip().startswith('#'):
        key, value = line.split('=', 1)
        lab[key.strip()] = ''.join(shlex.split(value))
key = lab['TAXIWAY_LITELLM_API_KEY']
assert env.get(b'ANTHROPIC_BASE_URL', b'').decode() == lab['TAXIWAY_LITELLM_BASE_URL'].rstrip('/'), 'session bypasses the lab gateway'
assert env.get(b'ANTHROPIC_CUSTOM_HEADERS', b'').decode() == 'x-litellm-api-key: Bearer ' + key, 'session lost the gateway key header'
assert env.get(b'ANTHROPIC_AUTH_TOKEN', b'').decode() == key, 'api-key mode must authenticate Claude with the gateway key'
city = tomllib.loads(pathlib.Path(sys.argv[3], 'city.toml').read_text())
assert city.get('include', []).count('taxiway.toml') == 1, 'city.toml must include the managed fragment once'
fragment = pathlib.Path(sys.argv[3], 'taxiway.toml')
assert fragment.stat().st_mode & 0o077 == 0, 'managed fragment must be private'
assert key not in fragment.read_text(), 'managed fragment must reference, not inline, the gateway key'
args = (pathlib.Path('/proc') / pid / 'cmdline').read_bytes().split(b'\0')
efforts = [args[i + 1].decode() for i, arg in enumerate(args[:-1]) if arg == b'--effort']
assert efforts == [sys.argv[4]], 'session must run with the selected effort, got %s' % efforts
assert env.get(b'CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN') == b'1', 'session must keep the classic renderer (#260)'
alternate = subprocess.check_output(['tmux', '-L', sys.argv[1], 'display-message', '-p', '-t', sys.argv[2], '#{alternate_on}'], text=True).strip()
assert alternate == '0', 'session pane must stay on the main screen so tmux keeps its scrollback (#260), got alternate_on=%s' % alternate
`, e2eGascitySocket, session, e2eGascityCityDir, effort)
}

func assertE2EGascitySessions(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	// Persistent roles restart fresh after each drain, so one can be briefly
	// relaunching: require each to be active within a bounded wait.
	roles := []string{"gastown.mayor", "gastown.deacon", "e2e-fixture/gastown.witness"}
	var sessions []e2eGascitySession
	var missing []string
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(3 * time.Second) {
		sessions = e2eGascityAgentSessions(t, ctx, state, id)
		templates := map[string]bool{}
		for _, session := range sessions {
			templates[session.Template] = true
		}
		missing = nil
		for _, role := range roles {
			if !templates[role] {
				missing = append(missing, role)
			}
		}
		if len(missing) == 0 || time.Now().After(deadline) {
			break
		}
	}
	require.Empty(t, missing, "persistent sessions must be active: %s",
		runE2EGascity(t, ctx, state, id, "gc", "session", "list"))
	for _, session := range sessions {
		assertE2EClaudeEnvironment(t, state, id, e2eGascitySocket, session.SessionName)
		assertE2EGascityLaunch(t, state, id, session.SessionName)
		// Agents run under the trusted city (.gc/agents/*) or the trusted rig.
		require.True(t, strings.HasPrefix(session.WorkDir, e2eGascityCityDir+"/") || session.WorkDir == e2eGascityRepo,
			"session %s works outside the trusted roots: %s", session.SessionName, session.WorkDir)
	}
	assertE2EAgentWorkspaceTrusted(t, state, id, "claude-code", e2eGascityCityDir)
	assertE2EAgentWorkspaceTrusted(t, state, id, "claude-code", e2eGascityRepo)
}

// waitE2EGascityActive waits until Gas City reports the session active again;
// a relaunched pane can run Claude before the controller records it.
func waitE2EGascityActive(t *testing.T, ctx context.Context, state *RootState, id, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	var current string
	for time.Now().Before(deadline) {
		var list struct {
			Sessions []e2eGascitySession `json:"sessions"`
		}
		require.NoError(t, json.Unmarshal([]byte(runE2EGascity(t, ctx, state, id, "gc", "session", "list", "--json")), &list))
		for _, session := range list.Sessions {
			if session.ID == sessionID {
				current = session.State
			}
		}
		if current == "active" {
			return
		}
		time.Sleep(2 * time.Second)
	}
	require.FailNowf(t, "session did not become active", "%s: %s", sessionID, current)
}

// waitE2EGascityClaude waits for a session pane to run a replacement Claude.
func waitE2EGascityClaude(t *testing.T, ctx context.Context, state *RootState, id, session, previousPID string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	var pane string
	for time.Now().Before(deadline) {
		var stdout bytes.Buffer
		res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"tmux", "-L", e2eGascitySocket,
			"display-message", "-p", "-t", session, "#{pane_pid}|#{pane_dead}|#{pane_current_command}"}, Stdout: &stdout})
		require.NoError(t, err)
		pane = strings.TrimSpace(stdout.String())
		parts := strings.Split(pane, "|")
		if res.ExitCode == 0 && len(parts) == 3 && parts[0] != previousPID && parts[1] == "0" && (parts[2] == "claude" || parts[2] == "node") {
			return parts[0]
		}
		time.Sleep(2 * time.Second)
	}
	require.FailNowf(t, "session did not run Claude", "%s: %s", session, pane)
	return ""
}

func runE2EGascityReadinessActions(t *testing.T, state *RootState, id, stage string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	for _, session := range e2eGascityAgentSessions(t, ctx, state, id) {
		runE2EStep(t, "agent:send[controlled-readiness-probe,"+session.SessionName+"]@"+stage, func(t *testing.T) {
			// gc session submit is Gas City's native messaging API.
			observation := runE2EInteractiveProbe(t, state, id, e2eGascitySocket, session.SessionName,
				e2eGascityCityDir, "gc", "session", "submit", session.ID)
			runE2EAssert(t, "assert:interactive-response-completed", func(t *testing.T) {
				assertE2EInteractiveObservation(t, observation, false)
			})
		})
	}

	var fresh struct {
		SessionID   string `json:"session_id"`
		SessionName string `json:"session_name"`
		WorkDir     string `json:"work_dir"`
	}
	runE2EStep(t, "gc:session[new,fresh-workspace]@"+stage, func(t *testing.T) {
		// A session created after startup proves that configuration and trust
		// apply to every launch, not only to the sessions start observed.
		alias := fmt.Sprintf("readiness%x", time.Now().UnixNano())
		output := runE2EGascity(t, ctx, state, id, "gc", "session", "new", "e2e-fixture/claude", "--alias", alias, "--no-attach", "--json")
		require.NoError(t, json.Unmarshal([]byte(output), &fresh), "gc session new: %s", output)
		waitE2EGascityClaude(t, ctx, state, id, fresh.SessionName, "")
		waitE2EGascityActive(t, ctx, state, id, fresh.SessionID)
		runE2EAssert(t, "assert:fresh-session-configured-and-trusted", func(t *testing.T) {
			require.Equal(t, e2eGascityRepo, fresh.WorkDir)
			assertE2EClaudeEnvironment(t, state, id, e2eGascitySocket, fresh.SessionName)
			assertE2EGascityLaunch(t, state, id, fresh.SessionName)
			assertE2EAgentWorkspaceTrusted(t, state, id, "claude-code", fresh.WorkDir)
		})
	})
	runE2EStep(t, "agent:send[fresh-session-readiness-probe]@"+stage, func(t *testing.T) {
		observation := runE2EInteractiveProbe(t, state, id, e2eGascitySocket, fresh.SessionName,
			e2eGascityCityDir, "gc", "session", "submit", fresh.SessionID)
		runE2EAssert(t, "assert:interactive-response-completed", func(t *testing.T) {
			assertE2EInteractiveObservation(t, observation, false)
		})
	})
	runE2EStep(t, "gc:session[close,fresh-workspace]@"+stage, func(t *testing.T) {
		runE2EGascity(t, ctx, state, id, "gc", "session", "close", fresh.SessionID)
	})
}

// Exercise Gas City's native fresh restart of persistent roles, not a Lab
// down/up: the controller relaunches them from the same configuration.
func runE2EGascityHandoff(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	for _, role := range []string{"e2e-fixture/gastown.witness", "gastown.mayor"} {
		runE2EStep(t, fmt.Sprintf("gc:session[reset,%s]", role), func(t *testing.T) {
			var target e2eGascitySession
			for _, session := range e2eGascityAgentSessions(t, ctx, state, id) {
				if session.Template == role {
					target = session
				}
			}
			require.NotEmpty(t, target.SessionName, "%s must be active before reset", role)
			before := strings.TrimSpace(runE2EGascity(t, ctx, state, id, "tmux", "-L", e2eGascitySocket,
				"display-message", "-p", "-t", target.SessionName, "#{pane_pid}"))
			runE2EGascity(t, ctx, state, id, "gc", "session", "reset", target.ID)
			waitE2EGascityClaude(t, ctx, state, id, target.SessionName, before)
			waitE2EGascityActive(t, ctx, state, id, target.ID)
			runE2EAssert(t, "assert:replacement-process-model-and-gateway-preserved", func(t *testing.T) {
				assertE2EClaudeEnvironment(t, state, id, e2eGascitySocket, target.SessionName)
				assertE2EGascityLaunch(t, state, id, target.SessionName)
				if role == "gastown.mayor" {
					assertE2EGascitySessions(t, state, id)
				}
			})
		})
	}
}

func e2eGascityFixtureWorkspace(t *testing.T) e2eFixtureWorkspace {
	t.Helper()
	return e2eFixtureWorkspace{
		checkCommand: strings.Join([]string{
			"test -f '" + e2eGascityCityDir + "/city.toml'",
			"git -C '" + e2eGascityRepo + "' rev-parse --is-inside-work-tree >/dev/null",
			`cd '` + e2eGascityCityDir + `' && PATH="$HOME/.local/bin:$PATH" gc rig list --json 2>/dev/null | jq -e '.rigs[] | select(.name == "e2e-fixture" and .path == "` + e2eGascityRepo + `")' >/dev/null`,
			// `gc rig add` changes the clone, as docs/orchestrators/gascity.md says: one
			// commit, and no other tracked file than .gitignore and those under .beads/.
			`cd '` + e2eGascityRepo + `' && git rev-parse '@{upstream}' >/dev/null`,
			`commits="$(git log --format=%s '@{upstream}..HEAD')"`,
			`{ [ "$commits" = 'bd init: initialize beads issue tracking' ] || { printf 'local commits in the rig checkout:\n%s\n' "$commits"; false; }; }`,
			`other="$(git diff --name-only '@{upstream}' -- ':(top,exclude).beads' ':(top,exclude).gitignore')"`,
			`{ [ -z "$other" ] || { printf 'other tracked files changed in the rig checkout:\n%s\n' "$other"; false; }; }`,
		}, " && "),
		description: e2eGascityCityDir + "/city.toml, git workspace " + e2eGascityRepo + " and its e2e-fixture rig, changed by Gas City only as documented",
		repository:  e2eGascityRepo,
	}
}

func runE2ERecordScenario(t *testing.T, root *cobra.Command, tb *dockerTestBuf, state *RootState, lab, orch string) {
	t.Helper()
	const recordName = "e2e-status"

	var castPath, recorderTTY string
	const captureMarker = "TAXIWAY_RECORDING_E2E_MARKER"
	recordingPresent := false
	t.Cleanup(func() {
		if !recordingPresent {
			return
		}
		_, _, _ = execDockerRoot(t, root, tb, "record", "rm", lab, "--name", recordName, "--force")
	})

	runE2EStep(t, "taxiway:record[start,--name=e2e-status]", func(t *testing.T) {
		out := runE2ECommand(t, root, tb, "record", "start", lab, "--name", recordName)
		recordingPresent = true
		runE2EAssert(t, "assert:recording-started", func(t *testing.T) {
			require.Contains(t, out, "Recording started: "+recordName)
			require.Contains(t, out, ".cast")
		})

		runE2EAssert(t, "assert:recorder-client-live", func(t *testing.T) {
			session := requireE2ERecordingSession(t, state, lab, recordName)
			t.Cleanup(func() {
				if !t.Failed() {
					return
				}
				data, err := os.ReadFile(session.CastPathHost)
				if err != nil {
					t.Logf("recorder diagnostic: cast unreadable: %v", err)
					return
				}
				if len(data) > 2048 {
					data = data[:2048]
				}
				t.Logf("recorder diagnostic (bounded fixture cast): %s", data)
			})
			require.Eventually(t, func() bool {
				res, err := state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"tmux", "has-session", "-t", "=" + session.RecorderSession}})
				if err != nil || res.ExitCode != 0 {
					return false
				}
				var tty, clients bytes.Buffer
				res, err = state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"tmux", "show-option", "-qv", "-t", session.RecorderSession, "@taxiway-recorder-client"}, Stdout: &tty})
				if err != nil || res.ExitCode != 0 || strings.TrimSpace(tty.String()) == "" {
					return false
				}
				res, err = state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"tmux", "list-clients", "-F", "#{client_tty}"}, Stdout: &clients})
				if err != nil || res.ExitCode != 0 {
					return false
				}
				recorderTTY = strings.TrimSpace(tty.String())
				for _, client := range strings.Split(strings.TrimSpace(clients.String()), "\n") {
					if client == recorderTTY {
						return true
					}
				}
				return false
			}, 10*time.Second, 100*time.Millisecond, "recorder must remain alive with its own attached client before stop")
		})
	})

	statusInput := e2eExpectations(t, orch).recordInput
	runE2EStep(t, fmt.Sprintf("taxiway:shell[--input=%s]", statusInput), func(t *testing.T) {
		out := runE2ECommand(t, root, tb, "shell", lab, "--input", statusInput)
		runE2EAssert(t, "assert:shell-input-sent", func(t *testing.T) {
			require.Contains(t, out, "Sent to shell target:")
		})
	})

	runE2EStep(t, "tmux:display-message[recorder-capture-marker]", func(t *testing.T) {
		res, err := state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"tmux", "display-message", "-c", recorderTTY, "-d", "2000", captureMarker}})
		require.NoError(t, err)
		require.Zero(t, res.ExitCode)
		runE2EAssert(t, "assert:real-recorder-output-captured", func(t *testing.T) {
			session := requireE2ERecordingSession(t, state, lab, recordName)
			require.Eventually(t, func() bool {
				return strings.Contains(e2eCastOutput(session.CastPathHost), captureMarker)
			}, 10*time.Second, 100*time.Millisecond, "cast must contain output shown to the live recorder client")
		})
	})

	t.Cleanup(func() {
		_, _ = state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"tmux", "set-option", "-g", "prefix", "C-b"}})
	})
	runE2EStep(t, "tmux:set-option[prefix=C-a]", func(t *testing.T) {
		res, err := state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"tmux", "set-option", "-g", "prefix", "C-a"}})
		require.NoError(t, err)
		require.Zero(t, res.ExitCode)
		runE2EAssert(t, "assert:recorder-survives-nondefault-prefix", func(t *testing.T) {
			var prefix bytes.Buffer
			res, err = state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"tmux", "show-option", "-gv", "prefix"}, Stdout: &prefix})
			require.NoError(t, err)
			require.Zero(t, res.ExitCode)
			require.Equal(t, "C-a", strings.TrimSpace(prefix.String()))
			session := requireE2ERecordingSession(t, state, lab, recordName)
			res, err = state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"tmux", "has-session", "-t", "=" + session.RecorderSession}})
			require.NoError(t, err)
			require.Zero(t, res.ExitCode)
		})
	})

	runE2EStep(t, "taxiway:record[stop]", func(t *testing.T) {
		out := runE2ECommand(t, root, tb, "record", "stop", lab)
		runE2EAssert(t, "assert:recording-stopped", func(t *testing.T) {
			require.Contains(t, out, "Recording stopped: "+recordName)
			session := requireE2ERecordingSession(t, state, lab, recordName)
			res, err := state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"tmux", "has-session", "-t", "=" + session.RecorderSession}})
			require.NoError(t, err)
			require.NotZero(t, res.ExitCode)
			res, err = state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"tmux", "has-session", "-t", "=" + orch}})
			require.NoError(t, err)
			require.Zero(t, res.ExitCode)
			require.Contains(t, out, ".cast")
		})
	})

	runE2EStep(t, e2eCommandStepAt("after-stop", "record", "list"), func(t *testing.T) {
		out := runE2ECommand(t, root, tb, "record", "list", lab)
		runE2EAssert(t, "assert:recording-listed", func(t *testing.T) {
			require.Contains(t, out, recordName)
			require.Contains(t, out, string(recording.StateStopped))
			require.Contains(t, out, ".cast")
		})
		runE2EAssert(t, "assert:recording-cast-written", func(t *testing.T) {
			session := requireE2ERecordingSession(t, state, lab, recordName)
			require.Equal(t, recording.StateStopped, session.State)
			require.NotEmpty(t, session.CastPathHost)
			castPath = session.CastPathHost
			assertE2EAsciicastFile(t, castPath, recordingDefaultCols, recordingDefaultRows)
		})
	})

	runE2EStep(t, "taxiway:record[start,stop,rm,list,duplicate-name]", func(t *testing.T) {
		first := requireE2ERecordingSession(t, state, lab, recordName)
		firstData, err := os.ReadFile(first.CastPathHost)
		require.NoError(t, err)
		runE2ECommand(t, root, tb, "record", "start", lab, "--name", recordName)
		runE2ECommand(t, root, tb, "record", "stop", lab, "--name", recordName)
		store := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), lab)
		idx, err := store.Load()
		require.NoError(t, err)
		runE2EAssert(t, "assert:existing-cast-preserved-on-duplicate-name", func(t *testing.T) {
			require.Len(t, idx.Sessions, 2)
			preserved, err := os.ReadFile(first.CastPathHost)
			require.NoError(t, err)
			require.Equal(t, firstData, preserved)
		})
		latest := idx.Sessions[1]
		require.NotEqual(t, first.ID, latest.ID)
		_, _, err = execDockerRoot(t, root, tb, "record", "rm", lab, "--name", recordName)
		runE2EAssert(t, "assert:ambiguous-remove-rejected-and-casts-preserved", func(t *testing.T) {
			require.ErrorContains(t, err, "ambiguous")
			require.FileExists(t, first.CastPathHost)
			require.FileExists(t, latest.CastPathHost)
		})
		out := runE2ECommand(t, root, tb, "record", "list", lab)
		runE2EAssert(t, "assert:duplicate-recording-id-listed", func(t *testing.T) {
			require.Contains(t, out, latest.ID)
		})
		runE2ECommand(t, root, tb, "record", "rm", lab, "--id", latest.ID)
		runE2EAssert(t, "assert:remove-by-id-preserves-other-cast", func(t *testing.T) {
			require.NoFileExists(t, latest.CastPathHost)
			require.FileExists(t, first.CastPathHost)
		})
	})
	// The lab can write the index. Point it outside the recordings, as a lab must not be able to.
	runE2EStep(t, "fixture:poison-recording-index[outside,symlink]", func(t *testing.T) {
		store := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), lab)
		indexPath := filepath.Join(store.Dir(), "recordings.json")
		original, err := os.ReadFile(indexPath)
		require.NoError(t, err)
		defer func() { require.NoError(t, os.WriteFile(indexPath, original, 0600)) }()
		outside := filepath.Join(t.TempDir(), "sentinel.cast")
		require.NoError(t, os.WriteFile(outside, []byte("harmless outside sentinel"), 0600))
		for _, mode := range []string{"outside", "symlink"} {
			var idx recording.Index
			require.NoError(t, json.Unmarshal(original, &idx))
			session := &idx.Sessions[0]
			session.CastPathHost = outside
			link := filepath.Join(store.Dir(), "containment.cast")
			if mode == "symlink" {
				session.CastPathHost = link
				session.CastPath = "/lab/recordings/containment.cast"
			}
			data, err := json.Marshal(idx)
			require.NoError(t, err)
			script := "printf %s " + shellQuote(string(data)) + " > /lab/recordings/recordings.json"
			if mode == "symlink" {
				script += "; ln -s " + shellQuote(outside) + " /lab/recordings/containment.cast"
			}
			res, err := state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"bash", "-lc", script}})
			require.NoError(t, err)
			require.Zero(t, res.ExitCode)
			defer os.Remove(link)
			for _, args := range [][]string{{"record", "list", lab}, {"record", "rm", lab, "--id", session.ID}, {"record", "analyze", lab, "--prompt-only"}} {
				out, _, err := execDockerRoot(t, root, tb, args...)
				runE2EAssert(t, "assert:unsafe-recording-rejected-and-files-preserved:"+mode+":"+args[1], func(t *testing.T) {
					require.Error(t, err)
					require.NotContains(t, out, outside)
					current, err := os.ReadFile(indexPath)
					require.NoError(t, err)
					require.Equal(t, data, current)
					sentinel, err := os.ReadFile(outside)
					require.NoError(t, err)
					require.Equal(t, "harmless outside sentinel", string(sentinel))
				})
			}
		}
		require.NoError(t, os.WriteFile(indexPath, original, 0600))
		prompt := runE2ECommand(t, root, tb, "record", "analyze", lab, "--prompt-only")
		runE2EAssert(t, "assert:restored-recording-included-in-analysis-prompt", func(t *testing.T) {
			captured, err := os.ReadFile(castPath)
			require.NoError(t, err)
			require.NotEmpty(t, captured)
			require.Contains(t, prompt, string(captured))
		})
	})
	// Another lab's index is unreadable: the global list must still show this lab's recordings.
	runE2EStep(t, "fixture:corrupt-index-and-record-list[global]", func(t *testing.T) {
		bad := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), "e2e-corrupt-index")
		require.NoError(t, bad.Save(recording.Index{}))
		defer os.RemoveAll(filepath.Dir(bad.Dir()))
		require.NoError(t, os.WriteFile(filepath.Join(bad.Dir(), "recordings.json"), []byte("invalid"), 0600))
		out, warning, err := execDockerRoot(t, root, tb, "record", "list")
		runE2EAssert(t, "assert:global-list-preserves-valid-recordings-and-warns", func(t *testing.T) {
			require.NoError(t, err)
			require.Contains(t, out, recordName)
			require.Contains(t, warning, "e2e-corrupt-index")
		})
	})
	runE2EStep(t, "taxiway:record[player,--write-only,symlink-fixture]", func(t *testing.T) {
		runE2ECommand(t, root, tb, "record", "player", lab, "--write-only")
		store := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), lab)
		root, err := store.OpenRoot(false)
		require.NoError(t, err)
		defer root.Close()
		server := httptest.NewServer(http.FileServer(http.FS(recording.PlayerFiles(root))))
		defer server.Close()
		client := &http.Client{Timeout: 5 * time.Second}
		runE2EAssert(t, "assert:offline-player-assets-and-cast-served", func(t *testing.T) {
			for _, file := range []string{"index.html", "player/asciinema-player.min.js", "player/asciinema-player.css", "player/LICENSE", filepath.Base(castPath)} {
				response, err := client.Get(server.URL + "/" + file)
				require.NoError(t, err)
				data, err := io.ReadAll(response.Body)
				response.Body.Close()
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, response.StatusCode)
				require.NotEmpty(t, data)
				if file == "index.html" {
					require.NotContains(t, string(data), "https://")
					require.Contains(t, string(data), "player/asciinema-player.min.js")
				}
			}
		})
		outside := filepath.Join(t.TempDir(), "sentinel.cast")
		require.NoError(t, os.WriteFile(outside, []byte("harmless outside sentinel"), 0600))
		link := filepath.Join(store.Dir(), "containment.cast")
		require.NoError(t, os.Symlink(outside, link))
		defer os.Remove(link)
		response, err := client.Get(server.URL + "/containment.cast")
		require.NoError(t, err)
		data, err := io.ReadAll(response.Body)
		response.Body.Close()
		require.NoError(t, err)
		runE2EAssert(t, "assert:player-rejects-outside-symlink", func(t *testing.T) {
			require.NotEqual(t, http.StatusOK, response.StatusCode)
			require.NotContains(t, string(data), "harmless outside sentinel")
		})
	})
	runE2EStep(t, "taxiway:record[rm,--name=e2e-status]", func(t *testing.T) {
		out := runE2ECommand(t, root, tb, "record", "rm", lab, "--name", recordName)
		recordingPresent = false
		runE2EAssert(t, "assert:recording-removed", func(t *testing.T) {
			require.Contains(t, out, "Recording removed: "+recordName)
			if castPath != "" {
				require.NoFileExists(t, castPath)
			}
		})
	})

	runE2EStep(t, e2eCommandStepAt("after-rm", "record", "list"), func(t *testing.T) {
		out := runE2ECommand(t, root, tb, "record", "list", lab)
		runE2EAssert(t, "assert:recording-absent", func(t *testing.T) {
			require.NotContains(t, out, recordName)
		})
	})

	runE2ERecordWithTerminal(t, root, tb, state, lab, orch)

	for _, stoppedLab := range []bool{false, true} {
		for _, remove := range []bool{false, true} {
			name := fmt.Sprintf("e2e-recovery-stopped-%t-remove-%t", stoppedLab, remove)
			runE2EStep(t, "taxiway:record[start,interrupt,stop-or-rm,recovery,"+name+"]", func(t *testing.T) {
				runE2ECommand(t, root, tb, "record", "start", lab, "--name", name)
				session := requireE2ERecordingSession(t, state, lab, name)
				runE2EAssert(t, "assert:recovery-recording-cast-started", func(t *testing.T) {
					assertE2EAsciicastFile(t, session.CastPathHost, recordingDefaultCols, recordingDefaultRows)
				})
				var cast *os.File
				if stoppedLab {
					runE2ECommand(t, root, tb, "down", lab)
				} else {
					// Still readable once the recording is removed.
					var err error
					cast, err = os.Open(session.CastPathHost)
					require.NoError(t, err)
					defer cast.Close()
					res, err := state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{
						Argv: []string{"tmux", "kill-session", "-t", "=" + session.RecorderSession},
					})
					require.NoError(t, err)
					require.Zero(t, res.ExitCode)
				}
				if remove {
					runE2ECommand(t, root, tb, "record", "rm", lab, "--name", name, "--force")
					runE2EAssert(t, "assert:interrupted-recording-force-removed", func(t *testing.T) {
						require.NoFileExists(t, session.CastPathHost)
					})
					out := runE2ECommand(t, root, tb, "record", "list", lab)
					runE2EAssert(t, "assert:removed-recovery-recording-absent", func(t *testing.T) {
						require.NotContains(t, out, name)
					})
				} else {
					runE2ECommand(t, root, tb, "record", "stop", lab, "--name", name)
					runE2EAssert(t, "assert:interrupted-recording-reconciled-stopped", func(t *testing.T) {
						recovered := requireE2ERecordingSession(t, state, lab, name)
						require.Equal(t, recording.StateStopped, recovered.State)
						require.NotNil(t, recovered.StoppedAt)
						assertE2EAsciicastFile(t, session.CastPathHost, recordingDefaultCols, recordingDefaultRows)
					})
					runE2ECommand(t, root, tb, "record", "rm", lab, "--name", name)
				}
				if !stoppedLab {
					runE2EAssert(t, "assert:killed-recorder-is-gone", func(t *testing.T) {
						require.Eventually(t, func() bool { return !e2eRecorderLeft(state, lab, orch, session) },
							5*time.Second, 100*time.Millisecond, "no process and no tmux client of the recorder must be left")
					})
					recorded, err := io.ReadAll(cast)
					require.NoError(t, err)
					require.NotEmpty(t, recorded)
					runE2EStep(t, "lab:write[after-the-kill]", func(t *testing.T) {
						writeE2ESessionRow(t, state, lab, orch, 1, "TAXIWAY_AFTER_KILL_"+name)
						runE2EAssert(t, "assert:cast-no-longer-grows", func(t *testing.T) {
							time.Sleep(time.Second) // A recorder that goes on writes within milliseconds.
							more, err := io.ReadAll(cast)
							require.NoError(t, err)
							require.Empty(t, string(more), "nothing may follow what was recorded before the kill")
						})
					})
				}
				if stoppedLab {
					runE2ECommand(t, root, tb, "up", lab, "--skip-auth-check")
					runE2EAssert(t, "assert:shell-target-ready-after-recording-recovery", func(t *testing.T) {
						assertE2EShellCheck(t, root, tb, lab, orch)
					})
				}
			})
		}
	}
}

// runE2ERecordWithTerminal records while somebody watches the lab: the session keeps
// the size of that terminal, and the cast has room for its status line too. A second
// tmux server in the lab gives the terminal, which runs what `taxiway shell` runs.
func runE2ERecordWithTerminal(t *testing.T, root *cobra.Command, tb *dockerTestBuf, state *RootState, lab, orch string) {
	t.Helper()
	const (
		name         = "e2e-terminal"
		cols, rows   = 200, 55
		lastRowText  = "TAXIWAY_LAST_ROW_E2E_MARKER"
		terminalTmux = "taxiway-e2e-terminal"
	)
	tmux := func(argv ...string) (string, error) {
		var stdout bytes.Buffer
		res, err := state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: append([]string{"tmux"}, argv...), Stdout: &stdout})
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("tmux %v: exit code %d", argv, res.ExitCode)
		}
		return strings.TrimSpace(stdout.String()), err
	}
	watched := func() string {
		answer, err := tmux("display-message", "-p", "-t", orch, "#{session_attached} #{window_width}x#{window_height}")
		if err != nil {
			return err.Error()
		}
		return answer
	}
	recordingPresent := false
	t.Cleanup(func() {
		if recordingPresent {
			_, _, _ = execDockerRoot(t, root, tb, "record", "rm", lab, "--name", name, "--force")
		}
		_, _ = tmux("-L", terminalTmux, "kill-server")
	})

	runE2EStep(t, "taxiway:record[start,stop,rm,terminal-attached]", func(t *testing.T) {
		target, err := resolveShellTarget(context.Background(), state, config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()})
		require.NoError(t, err)
		_, err = tmux("-L", terminalTmux, "-f", "/dev/null", "new-session", "-d", "-x", fmt.Sprint(cols), "-y", fmt.Sprint(rows),
			"unset TMUX TMUX_PANE; "+target.Command)
		require.NoError(t, err)
		size := fmt.Sprintf("1 %dx%d", cols, rows)
		require.Eventually(t, func() bool { return watched() == size }, 10*time.Second, 100*time.Millisecond, "the terminal must be attached with its size")

		runE2ECommand(t, root, tb, "record", "start", lab, "--name", name)
		recordingPresent = true
		session := requireE2ERecordingSession(t, state, lab, name)
		runE2EAssert(t, "assert:cast-has-the-terminal-size-and-its-status-line", func(t *testing.T) {
			assertE2EAsciicastFile(t, session.CastPathHost, cols, rows+1)
		})
		runE2EAssert(t, "assert:watched-session-keeps-its-size", func(t *testing.T) {
			require.Equal(t, fmt.Sprintf("2 %dx%d", cols, rows), watched(), "the terminal and the recorder must be attached")
		})

		runE2EStep(t, "lab:write[last-row]", func(t *testing.T) {
			writeE2ESessionRow(t, state, lab, orch, rows, lastRowText)
			runE2EAssert(t, "assert:last-row-recorded", func(t *testing.T) {
				require.Eventually(t, func() bool { return strings.Contains(e2eCastOutput(session.CastPathHost), lastRowText) },
					10*time.Second, 100*time.Millisecond, "the cast must show the last row of the session")
			})
		})

		runE2ECommand(t, root, tb, "record", "stop", lab, "--name", name)
		runE2ECommand(t, root, tb, "record", "rm", lab, "--name", name)
		recordingPresent = false

		_, err = tmux("-L", terminalTmux, "kill-server")
		require.NoError(t, err)
		require.Eventually(t, func() bool { return strings.HasPrefix(watched(), "0 ") }, 10*time.Second, 100*time.Millisecond, "the terminal must be gone")
	})
}

// writeE2ESessionRow shows text on a row of the lab session. It writes to the terminal
// itself, with the cursor saved and restored, so that the agent gets no input, and again
// while the text is not there, since the agent can redraw that row. It fails
// if the session does not show the text: a cast that stays the same would prove nothing.
func writeE2ESessionRow(t *testing.T, state *RootState, lab, orch string, row int, text string) {
	t.Helper()
	res, err := state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{
		"sh", "-c", `pane="$(tmux display-message -p -t "$3" '#{pane_tty}')" || exit 1
for i in $(seq 100); do
	printf '\0337\033[%s;1H%s\0338' "$1" "$2" >"$pane" || exit 1
	sleep 0.02
	if tmux capture-pane -p -t "$3" | grep -qF -- "$2"; then exit 0; fi
done
exit 1`,
		"sh", fmt.Sprint(row), text, orch,
	}})
	require.NoError(t, err)
	require.Zero(t, res.ExitCode, "the session must show %q", text)
}

// e2eRecorderLeft tells whether a process of this recording, found by its own cast
// path, or a tmux client that is a recorder is left. It says yes when it cannot check.
func e2eRecorderLeft(state *RootState, lab, orch string, session recording.Session) bool {
	res, err := state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{Argv: []string{"pgrep", "-f", "--", session.CastPath}})
	if err != nil || res.ExitCode != 1 {
		return true
	}
	var clients bytes.Buffer
	res, err = state.Driver.Exec(context.Background(), idName(lab), driver.ExecRequest{
		Argv: []string{"tmux", "list-clients", "-t", orch, "-F", "#{client_flags}"}, Stdout: &clients,
	})
	return err != nil || res.ExitCode != 0 || strings.Contains(clients.String(), "ignore-size")
}

func requireE2ERecordingSession(t *testing.T, state *RootState, lab, name string) recording.Session {
	t.Helper()
	store := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), lab)
	idx, err := store.Load()
	require.NoError(t, err)
	for _, session := range idx.Sessions {
		if session.Name == name {
			return session
		}
	}
	require.FailNowf(t, "recording not found", "recording %q not found for lab %q", name, lab)
	return recording.Session{}
}

func assertE2EAsciicastFile(t *testing.T, path string, cols, rows int) {
	t.Helper()
	var data []byte
	var err error
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err = os.ReadFile(path)
		if err == nil && len(bytes.Split(bytes.TrimSpace(data), []byte("\n"))) >= 2 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	require.NoError(t, err)
	require.NotEmpty(t, data)

	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	require.GreaterOrEqual(t, len(lines), 2, "asciicast must contain a header and at least one event")
	var header struct {
		Version int `json:"version"`
		Width   int `json:"width"`
		Height  int `json:"height"`
	}
	require.NoError(t, json.Unmarshal(lines[0], &header))
	require.Equal(t, 2, header.Version)
	require.Equal(t, []int{cols, rows}, []int{header.Width, header.Height})
}

// e2eCastOutput returns what a cast shows, or nothing while it cannot be read.
func e2eCastOutput(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var output strings.Builder
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n"))[1:] {
		var event []json.RawMessage
		if json.Unmarshal(line, &event) != nil || len(event) != 3 {
			continue
		}
		var kind, text string
		if json.Unmarshal(event[1], &kind) == nil && kind == "o" && json.Unmarshal(event[2], &text) == nil {
			output.WriteString(text)
		}
	}
	return output.String()
}

func e2eGastownFixtureWorkspace(t *testing.T) e2eFixtureWorkspace {
	t.Helper()
	rawCrew, err := userLookup()
	require.NoError(t, err)
	crewName := sanitizeIdentifier(rawCrew)
	hqMarker := "/lab/work/gt/.taxiway-hq-initialized"
	rigDir := "/lab/work/gt/e2e_fixture"
	crewDir := rigDir + "/crew/" + crewName
	return e2eFixtureWorkspace{
		checkCommand: strings.Join([]string{
			"test -f '" + hqMarker + "'",
			"test -d '" + rigDir + "'",
			"test -d '" + crewDir + "'",
			"git -C '" + crewDir + "' rev-parse --is-inside-work-tree >/dev/null",
		}, " && "),
		description: hqMarker + ", " + rigDir + ", and git workspace " + crewDir,
		repository:  crewDir,
	}
}

func e2ePlainFixtureWorkspace(t *testing.T) e2eFixtureWorkspace {
	t.Helper()
	const workspaceDir = "/lab/work/e2e-fixture"
	return e2eFixtureWorkspace{
		checkCommand: "test -d '" + workspaceDir + "/.git'",
		description:  workspaceDir + "/.git",
		repository:   workspaceDir,
	}
}

func ensureE2ERuntimeInitialized(t *testing.T, root *cobra.Command, tb *dockerTestBuf) {
	t.Helper()
	e2eObservabilityStartMutex.Lock()
	defer e2eObservabilityStartMutex.Unlock()
	runE2ECommand(t, root, tb, "init")
	runE2ECommand(t, root, tb, "status")
}

func assertE2EObservabilityRunning(t *testing.T, state *RootState) {
	t.Helper()
	runtime := state.observabilityRuntime()
	proxy := state.proxyRuntime()

	require.Equal(t, "running", e2eDockerContainerState(t, proxy.Container), "proxy must be running")
	for _, service := range observabilityComposeServices() {
		name := runtime.ComposeProject + "-" + service + "-1"
		require.Equal(t, "running", e2eDockerContainerState(t, name), "%s must be running", name)
	}
	require.True(t, e2eDockerNetworkExists(t, runtime.DockerNetwork()), "observability network must exist")
	require.NotEmpty(t, e2eDockerNames("volume", runtime.ComposeProject+"_"), "observability volumes must exist")
}

func assertE2EObservabilityStopped(t *testing.T, state *RootState) {
	t.Helper()
	runtime := state.observabilityRuntime()
	proxy := state.proxyRuntime()

	require.Equal(t, "running", e2eDockerContainerState(t, proxy.Container), "proxy must keep running")
	for _, service := range observabilityComposeServices() {
		name := runtime.ComposeProject + "-" + service + "-1"
		require.NotEqual(t, "running", e2eDockerContainerState(t, name), "%s must be stopped", name)
	}
	require.True(t, e2eDockerNetworkExists(t, runtime.DockerNetwork()), "observability network must be preserved")
	require.NotEmpty(t, e2eDockerNames("volume", runtime.ComposeProject+"_"), "observability volumes must be preserved")
}

func assertE2ERuntimeDestroyed(t *testing.T, state *RootState) {
	t.Helper()
	runtime := state.observabilityRuntime()
	proxy := state.proxyRuntime()

	require.Equal(t, "missing", e2eDockerContainerState(t, proxy.Container), "proxy must be removed")
	require.False(t, e2eDockerNetworkExists(t, proxy.DockerNetwork()), "proxy network must be removed")
	require.Empty(t, e2eDockerNames("container", runtime.ComposeProject+"-"), "observability containers must be removed")
	require.Empty(t, e2eDockerNames("volume", runtime.ComposeProject+"_"), "observability volumes must be removed")
	require.False(t, e2eDockerNetworkExists(t, runtime.DockerNetwork()), "observability network must be removed")
	require.NoDirExists(t, proxy.StateDir, "proxy state dir must be removed")
	require.NoDirExists(t, runtime.StateDir, "observability state dir must be removed")
	require.NoDirExists(t, config.StateDir(state.Flags.StateDir, state.RepoDir), "lab state dir must be removed")
}

// assertE2EDockerResourcesLabelled checks that the reaper would find every resource of
// the scenario if the run were killed now, except the proxy's own container and network.
func assertE2EDockerResourcesLabelled(t *testing.T, state *RootState) {
	t.Helper()
	proxy := state.proxyRuntime()
	for _, kind := range []string{"container", "volume", "network"} {
		var expected []string
		for _, name := range e2eDockerNames(kind, "") {
			if strings.Contains(name, proxy.ContextID) && name != proxy.Container && name != proxy.DockerNetwork() {
				expected = append(expected, name)
			}
		}
		require.NotEmpty(t, expected, kind)
		found, unclear, err := e2eResources(context.Background(), kind, proxy.ContextID)
		require.NoError(t, err)
		require.Empty(t, unclear, kind)
		require.ElementsMatch(t, expected, found, kind)
	}
}

func e2eDockerContainerState(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("docker", "inspect", "--format", "{{.State.Status}}", name).CombinedOutput()
	if err != nil {
		return "missing"
	}
	state := strings.TrimSpace(string(out))
	if state == "" {
		return "unknown"
	}
	return state
}

func e2eDockerNetworkExists(t *testing.T, name string) bool {
	t.Helper()
	err := exec.Command("docker", "network", "inspect", name).Run()
	return err == nil
}

// Protocol fixtures extend the same upstream used by the existing lifecycle
// scenarios. Unique input markers keep background roles away from fixture replies.
type e2eProtocolFixture struct {
	status            int
	contentType, body string
	requests          []e2eProtocolRequest
}

type e2eProtocolRequest struct {
	path    string
	headers http.Header
	payload map[string]any
}

type e2eModelUpstream struct {
	baseURL  string
	mu       sync.Mutex
	fixtures map[string]*e2eProtocolFixture
}

func startE2EFakeModelUpstream(t *testing.T) *e2eModelUpstream {
	t.Helper()
	var mu sync.Mutex
	var modelCalls int
	var requests []string
	fixtureUpstream := &e2eModelUpstream{fixtures: map[string]*e2eProtocolFixture{}}
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/v1/models" {
			writeE2EJSON(t, w, map[string]any{"object": "list", "data": []map[string]any{{"id": "e2e-smoke", "object": "model", "owned_by": "taxiway-e2e"}}})
			return
		}
		if r.Method == http.MethodPost && (r.URL.Path == "/v1/messages" || r.URL.Path == "/backend-api/codex/responses") {
			var payload struct {
				Model  string `json:"model"`
				Stream bool   `json:"stream"`
			}
			body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
			if err != nil || json.Unmarshal(body, &payload) != nil {
				http.Error(w, "invalid fixture request", http.StatusBadRequest)
				return
			}
			fixtureUpstream.mu.Lock()
			for marker, fixture := range fixtureUpstream.fixtures {
				if bytes.Contains(body, []byte(marker)) {
					var decoded map[string]any
					require.NoError(t, json.Unmarshal(body, &decoded))
					fixture.requests = append(fixture.requests, e2eProtocolRequest{r.URL.Path, r.Header.Clone(), decoded})
					status, contentType, response := fixture.status, fixture.contentType, fixture.body
					fixtureUpstream.mu.Unlock()
					w.Header().Set("Content-Type", contentType)
					w.WriteHeader(status)
					_, _ = io.WriteString(w, response)
					return
				}
			}
			fixtureUpstream.mu.Unlock()
			if r.URL.Path == "/v1/messages" {
				providerKeyMatches := r.Header.Get("x-api-key") == "sk-e2e-upstream"
				authorizationPresent := r.Header.Get("Authorization") != ""
				if !providerKeyMatches || authorizationPresent {
					t.Errorf("Anthropic API fixture auth mismatch: provider-key-match=%t, authorization-present=%t", providerKeyMatches, authorizationPresent)
					http.Error(w, "fixture-upstream-auth-mismatch", http.StatusUnauthorized)
					return
				}
			}
			mu.Lock()
			modelCalls++
			mu.Unlock()
			responseText := e2eFakeModelResponse
			nonces := regexp.MustCompile(`taxiway-readiness-[0-9a-f]+(?:-blocked)?`).FindAll(body, -1)
			if len(nonces) > 0 {
				lastNonce := nonces[len(nonces)-1]
				if bytes.HasSuffix(lastNonce, []byte("-blocked")) {
					http.Error(w, "fixture-request-blocked", http.StatusForbidden)
					return
				}
				responseText = fmt.Sprintf("%x", sha256.Sum256(lastNonce))
			}
			if r.URL.Path == "/v1/messages" {
				message := map[string]any{
					"id": "msg-taxiway-e2e", "type": "message", "role": "assistant", "model": payload.Model,
					"content":     []map[string]any{{"type": "text", "text": responseText}},
					"stop_reason": "end_turn", "stop_sequence": nil,
					"usage": map[string]any{"input_tokens": 1, "output_tokens": 1},
				}
				if !payload.Stream {
					writeE2EJSON(t, w, message)
					return
				}
				message["content"], message["stop_reason"] = []any{}, nil
				w.Header().Set("Content-Type", "text/event-stream")
				for _, event := range []map[string]any{
					{"type": "message_start", "message": message},
					{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
					{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": responseText}},
					{"type": "content_block_stop", "index": 0},
					{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 1}},
					{"type": "message_stop"},
				} {
					data, _ := json.Marshal(event)
					_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
				}
				return
			}
			item := map[string]any{
				"id": "msg-taxiway-e2e", "type": "message", "status": "completed", "role": "assistant",
				"content": []map[string]any{{"type": "output_text", "text": responseText, "annotations": []any{}}},
			}
			response := map[string]any{
				"id": "resp-taxiway-e2e", "object": "response", "created_at": time.Now().Unix(),
				"status": "completed", "model": payload.Model, "output": []any{item}, "error": nil, "incomplete_details": nil,
				"usage": map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2,
					"input_tokens_details": map[string]any{"cached_tokens": 0}, "output_tokens_details": map[string]any{"reasoning_tokens": 0}},
			}
			started := map[string]any{}
			for key, value := range response {
				started[key] = value
			}
			started["status"] = "in_progress"
			started["output"] = []any{}
			w.Header().Set("Content-Type", "text/event-stream")
			for _, event := range []map[string]any{
				{"type": "response.created", "response": started, "sequence_number": 0},
				{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"id": "msg-taxiway-e2e", "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}}, "sequence_number": 1},
				{"type": "response.content_part.added", "output_index": 0, "content_index": 0, "item_id": "msg-taxiway-e2e", "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}, "sequence_number": 2},
				{"type": "response.output_text.delta", "output_index": 0, "content_index": 0, "item_id": "msg-taxiway-e2e", "delta": responseText, "sequence_number": 3},
				{"type": "response.output_text.done", "output_index": 0, "content_index": 0, "item_id": "msg-taxiway-e2e", "text": responseText, "sequence_number": 4},
				{"type": "response.output_item.done", "output_index": 0, "item": item, "sequence_number": 5},
				{"type": "response.completed", "response": response, "sequence_number": 6},
			} {
				data, _ := json.Marshal(event)
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
			}
			return
		}
		http.NotFound(w, r)
	}))
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if t.Failed() {
			t.Logf("fake upstream model requests: %d; all requests: %s", modelCalls, strings.Join(requests, ", "))
			return
		}
		require.Greater(t, modelCalls, 0, "fake upstream must receive at least one model request; all requests: %s", strings.Join(requests, ", "))
	})
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	fixtureUpstream.baseURL = "http://host.docker.internal:" + port
	return fixtureUpstream
}

func writeE2EJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	require.NoError(t, json.NewEncoder(w).Encode(value))
}

func configureE2ELiteLLMModelCatalog(t *testing.T, state *RootState, fakeUpstreamBaseURL string) {
	t.Helper()
	catalog := e2eSourceModelCatalog(t)
	selected := map[string]bool{
		e2ePrincipalModel(t, "codex"):       true,
		e2ePrincipalModel(t, "claude-code"): true,
		e2ePrincipalModel(t, "gastown"):     true,
		e2ePrincipalModel(t, "gascity"):     true,
	}
	// Keep public IDs/providers but send every inference request to the fixture.
	// Freeze lifecycle statuses in this snapshot instead of waiting on public dates.
	for i := range catalog.Models {
		model := &catalog.Models[i]
		model.Status = model.StatusAt(modelNow())
		model.RetirementDate = ""
		if selected[model.Name] && !e2eUsesManifestDefault(t) {
			model.Status = "deprecated"
		}
		if model.Provider == "chatgpt" {
			model.APIBase = fakeUpstreamBaseURL + "/backend-api/codex"
			model.API = "responses"
		} else {
			model.APIBase = fakeUpstreamBaseURL
			model.APIKey = "sk-e2e-upstream"
		}
	}
	for _, orch := range []string{"codex", "claude-code"} {
		prefix := "claude"
		if orch == "codex" {
			prefix = "gpt"
		}
		principal := e2ePrincipalModel(t, orch)
		for _, status := range []string{"deprecated", "retired"} {
			catalog.Models = append(catalog.Models, modelcatalog.Model{
				Name: prefix + "-e2e-" + status, Provider: e2eModelProvider(orch),
				Upstream: principal, Status: status, Replacement: principal,
			})
		}
	}
	data, err := yaml.Marshal(catalog)
	require.NoError(t, err)
	modelsPath := filepath.Join(state.RepoDir, "infra", "gateway", "litellm", "models.yaml")
	require.NoError(t, os.WriteFile(modelsPath, data, 0o644))
	// ChatGPT's native adapter resolves its base through this environment
	// variable even when model parameters contain api_base. Set it in the
	// copied callback loaded inside the test sidecar, never in shipped assets.
	mapperPath := liteLLMCodexSessionMapperAssetPath(state)
	mapper, err := os.ReadFile(mapperPath)
	require.NoError(t, err)
	mapper = append(mapper, []byte(fmt.Sprintf("\nimport os\nos.environ['CHATGPT_API_BASE'] = %q\n", fakeUpstreamBaseURL+"/backend-api/codex"))...)
	require.NoError(t, os.WriteFile(mapperPath, mapper, 0o644))
	// TestMain isolates HOME. Only fake credentials are created, never host auth.
	requirePathUnder(t, defaultCodexAuthFile(), e2eTestRoot)
	require.NoError(t, os.MkdirAll(filepath.Dir(defaultCodexAuthFile()), 0o700))
	require.NoError(t, os.WriteFile(defaultCodexAuthFile(), []byte(`{
  "access_token":"e2e-fake-access", "refresh_token":"e2e-fake-refresh",
  "id_token":"e2e-fake-id", "account_id":"e2e-fake-account", "expires_at":32503680000
 }`), 0o600))
	converted, err := ensureLiteLLMChatGPTAuth(authStateDir(state), true)
	require.NoError(t, err)
	require.True(t, converted, "fixture auth must be provisioned before starting ChatGPT routes")
	cache := liteLLMChatGPTAuthStatePath(authStateDir(state))
	for path, want := range map[string]os.FileMode{filepath.Dir(cache): 0o700, cache: 0o600} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, want, info.Mode().Perm(), "ChatGPT token cache must stay private: %s", path)
	}
}

// assertE2EAsciinemaVersion accepts no fallback: another version also records, and
// would hide that the pinned one was not installed.
func assertE2EAsciinemaVersion(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var stdout bytes.Buffer
	result, err := state.Driver.Exec(ctx, id, driver.ExecRequest{Argv: []string{"asciinema", "--version"}, Stdout: &stdout})
	require.NoError(t, err)
	require.Zero(t, result.ExitCode)
	require.Equal(t, "asciinema 3.2.1", strings.TrimSpace(stdout.String()),
		"the lab does not have the pinned asciinema. If its download failed, the cause is outside this code: see the asciinema warnings in the bootstrap output above.")
}

func assertE2ENodeToolchain(t *testing.T, state *RootState, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	result, err := state.Driver.Exec(ctx, id, driver.ExecRequest{
		Argv:   []string{"bash", "-lc", "set -e; node --version; npm --version; corepack --version; command -v pnpm; command -v yarn"},
		Stdout: &stdout, Stderr: &stderr,
	})
	require.NoError(t, err)
	require.Zero(t, result.ExitCode, "Node.js, npm and Corepack toolchain: %s", stderr.String())
	versions := strings.Fields(stdout.String())
	require.Len(t, versions, 5)
	require.Regexp(t, `^v24\.[0-9]+\.[0-9]+$`, versions[0])
	require.Regexp(t, `^[0-9]+\.[0-9]+\.[0-9]+`, versions[1])
	require.Regexp(t, `^[0-9]+\.[0-9]+\.[0-9]+`, versions[2])
}

func assertE2EGatewayModels(t *testing.T, state *RootState, id, orch string) {
	t.Helper()
	ref, ok, err := state.Driver.ReadLabRef(context.Background(), id)
	require.NoError(t, err)
	require.True(t, ok)
	if e2eUsesManifestDefault(t) {
		_, persisted := ref.Settings["model"]
		require.False(t, persisted, "manifest default must not be persisted as an explicit setting")
	} else {
		require.Equal(t, e2eExpectations(t, orch).model, ref.Settings["model"], "explicit principal selection must persist")
	}
	values, err := readLabGatewayEnv(config.StateDir(state.Flags.StateDir, state.RepoDir), ref)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	res, err := state.Driver.Exec(ctx, id, driver.ExecRequest{
		Argv:   []string{"curl", "-fsS", "--max-time", "15", "-H", "x-litellm-api-key: Bearer " + values[labLiteLLMAPIKeyEnv], labLiteLLMBaseURL(state, ref) + "/v1/models"},
		Stdout: &stdout, Stderr: &stderr,
	})
	require.NoError(t, err)
	require.Equal(t, 0, res.ExitCode, "gateway model discovery from lab: %s", stderr.String())
	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))
	var names []string
	for _, model := range result.Data {
		names = append(names, model.ID)
	}
	// Controlled fixture entries give independent lifecycle expectations even
	// if parsing/status logic shared with production regresses.
	for _, prefix := range []string{"gpt", "claude"} {
		require.NotContains(t, names, prefix+"-e2e-deprecated")
		require.NotContains(t, names, prefix+"-e2e-retired")
	}
	require.Contains(t, names, e2ePrincipalModel(t, orch), "principal must remain exposed, including an explicitly selected deprecated model")
	require.ElementsMatch(t, e2eGatewayModelNames(t, orch), names,
		"gateway must expose the provider catalog, retain the selected deprecated principal, and exclude other providers/retired/unselected deprecated models")
}

func assertE2EGatewayRuntimeRunning(t *testing.T, state *RootState, lab, orch string) {
	t.Helper()
	ref := config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()}
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	route, err := readLabLiteLLMRoute(stateDir, ref)
	require.NoError(t, err)
	require.Equal(t, lab, route.Lab)
	require.Equal(t, labLiteLLMHost(lab), route.Host)
	require.NotEmpty(t, route.Project)

	composePath := filepath.Join(labGatewayDir(stateDir, ref), "litellm.compose.yml")
	out, err := exec.Command("docker", "compose", "-p", route.Project, "-f", composePath, "ps", "--status", "running", "--services").CombinedOutput()
	require.NoError(t, err, string(out))
	services := strings.Fields(string(out))
	require.Contains(t, services, "litellm")
	require.Contains(t, services, "postgres")
}

func assertE2EGatewayRequestRouted(t *testing.T, state *RootState, lab, orch string, upstream *e2eModelUpstream) {
	t.Helper()
	ref := config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()}
	values, err := readLabGatewayEnv(config.StateDir(state.Flags.StateDir, state.RepoDir), ref)
	require.NoError(t, err)
	apiKey := values[labLiteLLMAPIKeyEnv]
	require.NotEmpty(t, apiKey)
	for _, model := range e2eGatewayModelNames(t, orch) {
		t.Logf("routing model=%s from host and guest", model)
		{
			deadline := time.Now().Add(90 * time.Second)
			var lastErr error
			for time.Now().Before(deadline) {
				hostContent, err := callE2ELiteLLMModel(state, lab, apiKey, orch, model)
				if err == nil {
					labContent, labErr := callE2ELiteLLMModelFromLab(state, ref, apiKey, model)
					if labErr == nil {
						require.Equal(t, e2eFakeModelResponse, hostContent)
						require.Equal(t, e2eFakeModelResponse, labContent)
						lastErr = nil
						break
					}
					err = labErr
				}
				lastErr = err
				time.Sleep(2 * time.Second)
			}
			require.NoError(t, lastErr, "model %s must route via fake upstream %s\n%s", model, upstream.baseURL, collectE2ELiteLLMDiagnostics(t, state, ref, upstream.baseURL))
		}
	}

}

// These assertions run against the lifecycle scenario's real lab gateway, with
// its database and telemetry enabled. The fixture never opens another sidecar.
func assertE2EGatewayProtocol(t *testing.T, state *RootState, lab, orch string, upstream *e2eModelUpstream) {
	ref := config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()}
	values, err := readLabGatewayEnv(config.StateDir(state.Flags.StateDir, state.RepoDir), ref)
	require.NoError(t, err)
	apiKey := values[labLiteLLMAPIKeyEnv]
	require.NotEmpty(t, apiKey)
	t.Helper()
	contract := "model text response"
	request := func(t *testing.T, marker, endpoint, mode string, payload map[string]any, status int, contentType, reply string) ([]byte, []e2eProtocolRequest) {
		t.Helper()
		t.Logf("protocol contract=%s mode=%s model=%v expected_status=%d marker=%s", contract, mode, payload["model"], status, marker)
		fixture := &e2eProtocolFixture{status: status, contentType: contentType, body: reply}
		upstream.mu.Lock()
		upstream.fixtures[marker] = fixture
		upstream.mu.Unlock()
		defer func() { upstream.mu.Lock(); delete(upstream.fixtures, marker); upstream.mu.Unlock() }()
		data, err := json.Marshal(payload)
		require.NoError(t, err)
		req, err := http.NewRequest(http.MethodPost, state.proxyRuntime().BaseURL()+endpoint, bytes.NewReader(data))
		require.NoError(t, err)
		req.Host = labLiteLLMHost(lab)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-litellm-api-key", "Bearer "+apiKey)
		req.Header.Set("x-litellm-agent-id", "taxiway-e2e-protocol")
		if mode == "subscription" {
			req.Header.Set("Authorization", "Bearer sk-ant-oat01-e2e-fixture")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		client := &http.Client{Timeout: 30 * time.Second}
		var body []byte
		var responseCode int
		for {
			attempt := req.Clone(ctx)
			attempt.Body = io.NopCloser(bytes.NewReader(data))
			response, err := client.Do(attempt)
			require.NoError(t, err)
			body, err = io.ReadAll(io.LimitReader(response.Body, 1<<20))
			response.Body.Close()
			require.NoError(t, err)
			responseCode = response.StatusCode
			// Error fixtures exercise the real router, which briefly cools a
			// model down. Observe recovery before the next healthy-mode check;
			// never retry a provider-error fixture or an unrelated failure.
			if status == http.StatusOK && responseCode == http.StatusTooManyRequests &&
				bytes.Contains(body, []byte("All deployments for selected model are in cooldown")) {
				time.Sleep(time.Second)
				continue
			}
			break
		}
		require.Equal(t, status, responseCode, "fixture status; response: %s", redactE2EDiagnosticSecrets(string(body)))
		upstream.mu.Lock()
		captured := append([]e2eProtocolRequest(nil), fixture.requests...)
		upstream.mu.Unlock()
		require.NotEmpty(t, captured, "real lab gateway must call controlled upstream: status=%d model=%v response=%s", status, payload["model"], redactE2EDiagnosticSecrets(string(body)))
		for _, call := range captured {
			require.True(t, call.headers.Get("x-litellm-api-key") == "", "gateway key must not reach provider")
			if orch == "codex" {
				require.Equal(t, "/backend-api/codex/responses", call.path)
				require.True(t, call.headers.Get("Authorization") == "Bearer e2e-fake-access", "fake Codex auth must reach provider")
				require.True(t, call.headers.Get("chatgpt-account-id") == "e2e-fake-account", "fake account must reach provider")
			} else {
				require.Equal(t, "/v1/messages", strings.Split(call.path, "?")[0])
				if mode == "subscription" {
					require.True(t, call.headers.Get("Authorization") == "Bearer sk-ant-oat01-e2e-fixture", "fake subscription auth must reach provider")
				} else {
					require.True(t, call.headers.Get("x-api-key") == "sk-e2e-upstream", "fake API key must reach provider")
				}
			}
		}
		return body, captured
	}
	jsonText := func(t *testing.T, value any) string {
		data, err := json.Marshal(value)
		require.NoError(t, err)
		return string(data)
	}
	events := func(t *testing.T, body []byte) []map[string]any {
		var result []map[string]any
		for _, line := range bytes.Split(body, []byte("\n")) {
			if !bytes.HasPrefix(line, []byte("data: ")) || bytes.Equal(line[6:], []byte("[DONE]")) {
				continue
			}
			var event map[string]any
			require.NoError(t, json.Unmarshal(line[6:], &event))
			result = append(result, event)
		}
		require.NotEmpty(t, result, "fixture SSE response: %s", redactE2EDiagnosticSecrets(string(body)))
		return result
	}
	stream := func(t *testing.T, items []map[string]any) string {
		var body strings.Builder
		for _, event := range items {
			fmt.Fprintf(&body, "event: %s\ndata: %s\n\n", event["type"], jsonText(t, event))
		}
		return body.String()
	}
	marker := func() string { return fmt.Sprintf("taxiway-protocol-%x", time.Now().UnixNano()) }
	models := e2eGatewayModelNames(t, orch)
	modes := []string{"api-key", "subscription"}
	endpoint := "/v1/messages"
	if orch == "codex" {
		modes = []string{"chatgpt"}
		endpoint = "/v1/responses"
	}
	for _, mode := range modes {
		t.Logf("protocol auth mode=%s", mode)
		{
			anthropicReply := func(model string, content any, reason any) map[string]any {
				return map[string]any{"id": "msg_fixture", "type": "message", "role": "assistant", "model": model, "content": content, "stop_reason": reason, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 10, "output_tokens": 4}}
			}
			codexReply := func(model string, output any) map[string]any {
				return map[string]any{"id": "resp_fixture", "object": "response", "created_at": 1790950000, "status": "completed", "model": model, "output": output, "error": nil, "incomplete_details": nil, "usage": map[string]any{"input_tokens": 10, "output_tokens": 4, "total_tokens": 14, "input_tokens_details": map[string]any{"cached_tokens": 0}, "output_tokens_details": map[string]any{"reasoning_tokens": 0}}}
			}
			codexStream := func(model string, output []any) string {
				response := codexReply(model, output)
				initial := codexReply(model, []any{})
				initial["status"] = "in_progress"
				result := []map[string]any{{"type": "response.created", "response": initial, "sequence_number": 0}}
				for index, item := range output {
					result = append(result, map[string]any{"type": "response.output_item.done", "output_index": index, "item": item, "sequence_number": len(result)})
				}
				result = append(result, map[string]any{"type": "response.completed", "response": response, "sequence_number": len(result)})
				return stream(t, result)
			}
			text := map[string]any{"type": "message", "id": "msg_fixture", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": "Hello", "annotations": []any{}}}}
			contract = "model text response"
			for _, model := range models {
				m := marker()
				payload := map[string]any{"model": model, "max_tokens": 128, "messages": []any{map[string]any{"role": "user", "content": m}}}
				reply := jsonText(t, anthropicReply(model, []any{map[string]any{"type": "text", "text": "Hello"}}, "end_turn"))
				contentType := "application/json"
				if orch == "codex" {
					payload = map[string]any{"model": model, "stream": true, "input": []any{map[string]any{"role": "user", "content": m}}, "reasoning": map[string]any{"effort": "medium"}, "parallel_tool_calls": false}
					reply = codexStream(model, []any{text})
					contentType = "text/event-stream"
				}
				body, calls := request(t, m, endpoint, mode, payload, 200, contentType, reply)
				call := calls[0]
				require.Equal(t, model, call.payload["model"])
				if orch == "codex" {
					require.Equal(t, payload["input"], call.payload["input"])
					require.Equal(t, payload["reasoning"], call.payload["reasoning"])
					require.Equal(t, false, call.payload["parallel_tool_calls"])
					require.Equal(t, true, call.payload["stream"])
					require.Equal(t, false, call.payload["store"])
					require.Contains(t, call.payload["include"], "reasoning.encrypted_content")
					actual := events(t, body)
					require.Equal(t, "response.completed", actual[len(actual)-1]["type"])
					response := actual[len(actual)-1]["response"].(map[string]any)
					require.Equal(t, model, response["model"])
					require.Equal(t, []any{text}, response["output"])
				} else {
					require.Equal(t, payload["messages"], call.payload["messages"])
					var actual map[string]any
					require.NoError(t, json.Unmarshal(body, &actual))
					require.Equal(t, "end_turn", actual["stop_reason"])
					require.Equal(t, []any{map[string]any{"type": "text", "text": "Hello"}}, actual["content"])
				}
			}
			contract = "reasoning and tool result replay"
			model := models[0]
			m := marker()
			if orch == "codex" {
				reasoning := map[string]any{"type": "reasoning", "id": "rs_fixture", "summary": []any{}, "encrypted_content": "opaque-test-reasoning"}
				tool := map[string]any{"type": "function_call", "id": "fc_fixture", "call_id": "call_fixture", "name": "read_file", "arguments": "{\"path\":\"README.md\"}", "status": "completed"}
				payload := map[string]any{"model": model, "stream": true, "input": []any{map[string]any{"role": "user", "content": m}}, "tools": []any{map[string]any{"type": "function", "name": "read_file", "parameters": map[string]any{"type": "object", "properties": map[string]any{}}}}, "parallel_tool_calls": true}
				body, _ := request(t, m, endpoint, mode, payload, 200, "text/event-stream", codexStream(model, []any{reasoning, tool}))
				actual := events(t, body)
				require.Equal(t, "response.completed", actual[len(actual)-1]["type"])
				output := actual[len(actual)-1]["response"].(map[string]any)["output"].([]any)
				require.Equal(t, []any{reasoning, tool}, output)
				payload["input"] = append(append(payload["input"].([]any), output...), map[string]any{"type": "function_call_output", "call_id": "call_fixture", "output": "File contents"})
				_, calls := request(t, m, endpoint, mode, payload, 200, "text/event-stream", codexStream(model, []any{text}))
				require.Equal(t, payload["input"], calls[0].payload["input"])
				require.Equal(t, payload["tools"], calls[0].payload["tools"])
				require.Equal(t, true, calls[0].payload["parallel_tool_calls"])
			} else {
				thinking := map[string]any{"type": "thinking", "thinking": "", "signature": "test-opaque-signature"}
				tool := map[string]any{"type": "tool_use", "id": "toolu_fixture", "name": "read_file", "input": map[string]any{"path": "README.md"}}
				tools := []any{map[string]any{"name": "read_file", "description": "Read a file", "input_schema": map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}, "required": []any{"path"}}}}
				payload := map[string]any{"model": model, "max_tokens": 1024, "thinking": map[string]any{"type": "adaptive"}, "tools": tools, "messages": []any{map[string]any{"role": "user", "content": m}}}
				body, _ := request(t, m, endpoint, mode, payload, 200, "application/json", jsonText(t, anthropicReply(model, []any{thinking, tool}, "tool_use")))
				var actual map[string]any
				require.NoError(t, json.Unmarshal(body, &actual))
				require.Equal(t, []any{thinking, tool}, actual["content"])
				require.Equal(t, "tool_use", actual["stop_reason"])
				payload["messages"] = append(payload["messages"].([]any), map[string]any{"role": "assistant", "content": actual["content"]}, map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_fixture", "content": "File contents"}}})
				_, calls := request(t, m, endpoint, mode, payload, 200, "application/json", jsonText(t, anthropicReply(model, []any{map[string]any{"type": "text", "text": "Done"}}, "end_turn")))
				require.Equal(t, payload["messages"], calls[0].payload["messages"])
				require.Equal(t, payload["thinking"], calls[0].payload["thinking"])
				require.Equal(t, tools, calls[0].payload["tools"])
				contract = "streamed signature and text"
				expected := []map[string]any{
					{"type": "message_start", "message": anthropicReply(model, []any{}, nil)},
					{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "thinking", "thinking": "", "signature": ""}},
					{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "signature_delta", "signature": "test-opaque-signature"}},
					{"type": "content_block_stop", "index": 0},
					{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "text", "text": ""}},
					{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "text_delta", "text": "Hello"}},
					{"type": "content_block_stop", "index": 1},
					{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 4}},
					{"type": "message_stop"},
				}
				payload["stream"] = true
				body, _ = request(t, m, endpoint, mode, payload, 200, "text/event-stream", stream(t, expected))
				got := events(t, body)
				require.Len(t, got, len(expected))
				for i := range expected {
					require.Equal(t, expected[i]["type"], got[i]["type"])
				}
				require.Equal(t, expected[2]["delta"], got[2]["delta"])
				require.Equal(t, expected[5]["delta"], got[5]["delta"])
				require.Equal(t, expected[7]["delta"], got[7]["delta"])
			}
			// Distinct models avoid router cooldown masking the second provider error.
			contract = "provider error passthrough"
			for index, code := range []int{401, 429} {
				model := models[len(models)-2+index]
				m := marker()
				payload := map[string]any{"model": model, "max_tokens": 128, "messages": []any{map[string]any{"role": "user", "content": m}}}
				if orch == "codex" {
					payload = map[string]any{"model": model, "stream": true, "input": m}
				}
				errorType := map[int]string{401: "authentication_error", 429: "rate_limit_error"}[code]
				_, calls := request(t, m, endpoint, mode, payload, code, "application/json", jsonText(t, map[string]any{"type": "error", "error": map[string]any{"type": errorType, "message": "Fixture provider error"}}))
				for _, call := range calls {
					require.Equal(t, model, call.payload["model"])
				}
			}
		}
	}
}

func e2eModelRequest(orch, model string) (string, string) {
	if orch == "codex" {
		return "/v1/responses", fmt.Sprintf(`{"model":%q,"stream":true,"input":[{"role":"user","content":"smoke"}],"parallel_tool_calls":false}`, model)
	}
	return "/v1/messages", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"smoke"}],"max_tokens":8}`, model)
}

func callE2ELiteLLMModel(state *RootState, lab, apiKey, orch, model string) (string, error) {
	endpoint, body := e2eModelRequest(orch, model)
	req, err := http.NewRequest(http.MethodPost, state.proxyRuntime().BaseURL()+endpoint, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Host = labLiteLLMHost(lab)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-litellm-api-key", "Bearer "+apiKey)
	req.Header.Set("x-litellm-agent-id", "taxiway-e2e")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("LiteLLM returned %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	return e2eModelResponseText(orch, model, data)
}

func callE2ELiteLLMModelFromLab(state *RootState, ref config.LabRef, apiKey, model string) (string, error) {
	endpoint, body := e2eModelRequest(ref.Orch, model)
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := state.Driver.Exec(ctx, idName(ref.Lab), driver.ExecRequest{
		Workdir: "/lab/work",
		Argv: []string{"curl", "-fsS", "--max-time", "15",
			"-H", "Content-Type: application/json", "-H", "x-litellm-api-key: Bearer " + apiKey,
			"-H", "x-litellm-agent-id: taxiway-e2e", "--data", body, labLiteLLMBaseURL(state, ref) + endpoint},
		Stdout: &stdout, Stderr: &stderr,
	})
	if err != nil {
		return "", err
	}
	if result.ExitCode != 0 {
		return "", fmt.Errorf("lab gateway request exited %d: %s", result.ExitCode, strings.TrimSpace(stderr.String()))
	}
	return e2eModelResponseText(ref.Orch, model, stdout.Bytes())
}

func e2eModelResponseText(orch, model string, data []byte) (string, error) {
	if orch == "codex" {
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
				continue
			}
			var event struct {
				Type     string `json:"type"`
				Response struct {
					Model  string `json:"model"`
					Status string `json:"status"`
					Output []struct {
						Content []struct {
							Text string `json:"text"`
						} `json:"content"`
					} `json:"output"`
				} `json:"response"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
				return "", err
			}
			if event.Type == "response.completed" && event.Response.Model == model && event.Response.Status == "completed" && len(event.Response.Output) > 0 && len(event.Response.Output[0].Content) > 0 {
				return event.Response.Output[0].Content[0].Text, nil
			}
		}
		return "", fmt.Errorf("Codex stream did not complete for model %s", model)
	}
	var message struct {
		Model      string `json:"model"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(data, &message); err != nil {
		return "", err
	}
	if message.Model != model || message.StopReason != "end_turn" || len(message.Content) == 0 || message.Content[0].Type != "text" {
		return "", fmt.Errorf("Anthropic message did not complete for model %s", model)
	}
	return message.Content[0].Text, nil
}

func collectE2ELiteLLMDiagnostics(t *testing.T, state *RootState, ref config.LabRef, fakeUpstreamBaseURL string) string {
	t.Helper()
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	route, routeErr := readLabLiteLLMRoute(stateDir, ref)

	var b strings.Builder
	fmt.Fprintln(&b, "LiteLLM diagnostics:")
	if routeErr != nil {
		fmt.Fprintf(&b, "  route: %v\n", routeErr)
		return b.String()
	}
	fmt.Fprintf(&b, "  route service: %s\n", route.Service)
	fmt.Fprintf(&b, "  route host: %s\n", route.Host)
	proxy := state.proxyRuntime()
	fmt.Fprintf(&b, "  proxy container: %s\n", proxy.Container)
	fmt.Fprintf(&b, "  proxy resolved port: %d\n", proxy.Port)
	fmt.Fprintf(&b, "  proxy published port (docker port): %s\n", e2eCommandOutput("docker", "port", proxy.Container, "4000/tcp"))
	fmt.Fprintf(&b, "  proxy reachable from host (%s): %s\n", proxy.BaseURL(), e2eHostProxyProbe(proxy))
	fmt.Fprintf(&b, "  sidecar health from proxy: %s\n", e2eCommandOutput("docker", "exec", proxy.Container, "wget", "-qO-", "http://"+route.Service+":4000/health/liveliness"))
	sidecarContainer := labLiteLLMComposeProject(proxy.Context, proxy.ContextID, ref.Lab) + "-litellm-1"
	fmt.Fprintf(&b, "  sidecar container: %s\n", sidecarContainer)
	fmt.Fprintf(&b, "  fake upstream models from sidecar: %s\n", e2eCommandOutput("docker", "exec", sidecarContainer, "python", "-c", fmt.Sprintf("import urllib.request; print(urllib.request.urlopen(%q, timeout=5).read().decode())", fakeUpstreamBaseURL+"/v1/models")))
	fmt.Fprintf(&b, "  sidecar network: %s\n", e2eCommandOutput("docker", "inspect", sidecarContainer, "--format", "{{json .NetworkSettings.Networks}}"))
	fmt.Fprintf(&b, "  proxy network: %s\n", e2eCommandOutput("docker", "inspect", proxy.Container, "--format", "{{json .NetworkSettings.Networks}}"))
	fmt.Fprintf(&b, "  sidecar logs:\n%s\n", indentE2EDiagnostic(e2eCommandOutput("docker", "logs", "--tail", "120", sidecarContainer)))
	fmt.Fprintf(&b, "  proxy logs:\n%s\n", indentE2EDiagnostic(e2eCommandOutput("docker", "logs", "--tail", "120", proxy.Container)))
	return redactE2EDiagnosticSecrets(b.String())
}

func e2eHostProxyProbe(proxy proxyRuntime) string {
	if proxy.Port == 0 {
		return "no resolved port"
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(proxy.BaseURL() + "/health/liveliness")
	if err != nil {
		return err.Error()
	}
	defer resp.Body.Close()
	return resp.Status
}

func e2eCommandOutput(name string, args ...string) string {
	out, err := exec.Command(name, args...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text == "" {
			return err.Error()
		}
		return text + " (" + err.Error() + ")"
	}
	if text == "" {
		return "<empty>"
	}
	return text
}

func indentE2EDiagnostic(text string) string {
	if text == "" {
		return "    <empty>"
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, line := range lines {
		lines[i] = "    " + line
	}
	return strings.Join(lines, "\n")
}

func redactE2EDiagnosticSecrets(text string) string {
	re := regexp.MustCompile(`sk-[A-Za-z0-9._-]+`)
	return re.ReplaceAllString(text, "sk-[redacted]")
}

func assertE2EObservabilityTraceIngested(t *testing.T, state *RootState, lab, orch string) {
	t.Helper()
	ref := config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()}
	values, err := readLabGatewayEnv(config.StateDir(state.Flags.StateDir, state.RepoDir), ref)
	require.NoError(t, err)
	projectID := values[labLangfuseProjectIDEnv]
	require.NotEmpty(t, projectID)

	query := fmt.Sprintf("SELECT count() FROM traces WHERE project_id = '%s'", strings.ReplaceAll(projectID, "'", "''"))
	deadline := time.Now().Add(90 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		out, err := exec.Command("docker", "exec", state.observabilityRuntime().ClickHouseContainer(), "clickhouse-client", "--query", query).CombinedOutput()
		last = strings.TrimSpace(string(out))
		if err == nil && last != "" && last != "0" {
			return
		}
		time.Sleep(2 * time.Second)
	}
	require.Failf(t, "Langfuse trace not ingested", "project_id=%s last_count=%q", projectID, last)
}

// LiteLLM prices calls from the cost map it loaded at startup: the one
// downloaded from GitHub, or the one bundled in the image when that download
// fails. /model/info reports the prices the running gateway actually uses;
// ChatGPT routes are priced as their equivalent OpenAI API model.
func assertE2EGatewayModelsPriced(t *testing.T, state *RootState, lab, orch string) {
	t.Helper()
	ref := config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()}
	values, err := readLabGatewayEnv(config.StateDir(state.Flags.StateDir, state.RepoDir), ref)
	require.NoError(t, err)
	apiKey := values[labLiteLLMAPIKeyEnv]
	require.NotEmpty(t, apiKey)

	var data []byte
	deadline := time.Now().Add(90 * time.Second)
	for {
		data, err = getE2ELiteLLMModelInfo(state, lab, apiKey)
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(2 * time.Second)
	}
	require.NoError(t, err)
	var info struct {
		Data []struct {
			ModelName string `json:"model_name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(data, &info))
	var exposed []string
	for _, model := range info.Data {
		exposed = append(exposed, model.ModelName)
	}
	require.Subset(t, exposed, e2eGatewayModelNames(t, orch))
	unpriced, err := unpricedLiteLLMModels(data)
	require.NoError(t, err)
	require.Empty(t, unpriced, "lab gateway has no non-zero input/output price for these models")
}

func e2eGatewayGeneration(t *testing.T, state *RootState, ref config.LabRef) string {
	t.Helper()
	return e2eContainerGeneration(t, e2eLabLiteLLMContainer(state, ref))
}

func e2eContainerGeneration(t *testing.T, container string) string {
	t.Helper()
	out, err := exec.Command("docker", "inspect", "--format", "{{.Id}} {{.State.StartedAt}}", container).CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

// e2eStderrOf returns what a command writes to the process's stderr, and logs it
// without secrets when the command fails.
func e2eStderrOf(t *testing.T, run func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	require.NoError(t, err)
	defer file.Close()
	original := os.Stderr
	defer func() {
		os.Stderr = original
		if t.Failed() {
			shown, _ := os.ReadFile(file.Name())
			t.Logf("stderr:\n%s", redactE2EDiagnosticSecrets(string(shown)))
		}
	}()
	os.Stderr = file
	run()
	shown, err := os.ReadFile(file.Name())
	require.NoError(t, err)
	return string(shown)
}

func assertE2EGatewayLeftAlone(t *testing.T, state *RootState, ref config.LabRef, shown, before, added string) {
	t.Helper()
	require.Contains(t, shown, "still runs with an earlier configuration")
	require.Equal(t, before, e2eGatewayGeneration(t, state, ref), "another model list alone must not restart a running gateway")
	require.NotContains(t, e2eServedModelNames(t, state, ref), added)
}

// addE2ECatalogModel copies the principal model under another name in the lab
// runtime's catalog. It returns that name and the function that puts the catalog back.
func addE2ECatalogModel(t *testing.T, state *RootState, orch, status string) (string, func(*testing.T)) {
	t.Helper()
	path := liteLLMModelsAssetPath(state)
	original, err := os.ReadFile(path)
	require.NoError(t, err)
	catalog, err := parseLiteLLMModelCatalog(original)
	require.NoError(t, err)
	name := "taxiway-e2e-" + status
	index := slices.IndexFunc(catalog.Models, func(model modelcatalog.Model) bool { return model.Name == e2ePrincipalModel(t, orch) })
	require.GreaterOrEqual(t, index, 0)
	added := catalog.Models[index]
	added.Name, added.Status = name, status
	catalog.Models = append(catalog.Models, added)
	data, err := yaml.Marshal(catalog)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o644))
	return name, func(t *testing.T) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, original, 0o644))
	}
}

func e2eServedModelNames(t *testing.T, state *RootState, ref config.LabRef) []string {
	t.Helper()
	values, err := readLabGatewayEnv(config.StateDir(state.Flags.StateDir, state.RepoDir), ref)
	require.NoError(t, err)
	var data []byte
	deadline := time.Now().Add(90 * time.Second)
	for {
		data, err = getE2ELiteLLMModelInfo(state, ref.Lab, values[labLiteLLMAPIKeyEnv])
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(2 * time.Second)
	}
	require.NoError(t, err)
	var info struct {
		Data []struct {
			ModelName string `json:"model_name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(data, &info))
	var names []string
	for _, model := range info.Data {
		names = append(names, model.ModelName)
	}
	return names
}

func getE2ELiteLLMModelInfo(state *RootState, lab, apiKey string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, state.proxyRuntime().BaseURL()+"/model/info", nil)
	if err != nil {
		return nil, err
	}
	req.Host = labLiteLLMHost(lab)
	req.Header.Set("x-litellm-api-key", "Bearer "+apiKey)
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("LiteLLM /model/info returned %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	return data, nil
}

// LiteLLM exports its computed cost as llm.cost.total. Langfuse must record it
// as the provided cost rather than infer one from its own model price table.
func assertE2EGenerationCostProvided(t *testing.T, state *RootState, lab, orch string) {
	t.Helper()
	ref := config.LabRef{Lab: lab, Orch: orch, Driver: state.Driver.Name()}
	values, err := readLabGatewayEnv(config.StateDir(state.Flags.StateDir, state.RepoDir), ref)
	require.NoError(t, err)
	projectID := values[labLangfuseProjectIDEnv]
	require.NotEmpty(t, projectID)

	query := fmt.Sprintf("SELECT DISTINCT provided_model_name FROM observations WHERE project_id = '%s' "+
		"AND type = 'GENERATION' AND provided_cost_details['total'] > 0 FORMAT TSV", strings.ReplaceAll(projectID, "'", "''"))
	costed := e2eGatewayModelNames(t, orch)
	var missing []string
	var last string
	deadline := time.Now().Add(90 * time.Second)
	for {
		out, err := exec.Command("docker", "exec", state.observabilityRuntime().ClickHouseContainer(), "clickhouse-client", "--query", query).CombinedOutput()
		last = strings.TrimSpace(string(out))
		priced := map[string]bool{}
		if err == nil {
			for _, name := range strings.Fields(last) {
				priced[name] = true
			}
		}
		missing = missing[:0]
		for _, name := range costed {
			if !priced[name] {
				missing = append(missing, name)
			}
		}
		if len(missing) == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(2 * time.Second)
	}
	sort.Strings(missing)
	require.Empty(t, missing, "Langfuse generations without a provided non-zero cost; project_id=%s last=%q", projectID, last)
}

func assertE2EPhase(t *testing.T, stateDir, id string, phase phases.Phase) {
	t.Helper()
	require.True(t, phases.Done(stateDir, id, phase), "phase %s must be marked", phase)
}

func assertE2EList(t *testing.T, root *cobra.Command, tb *dockerTestBuf, lab, orch, state, phase string) {
	t.Helper()
	out := runE2ECommand(t, root, tb, "ls", lab)
	require.Contains(t, out, lab)
	require.Contains(t, out, orch)
	require.Contains(t, out, state)
	require.Contains(t, out, phase)
}
