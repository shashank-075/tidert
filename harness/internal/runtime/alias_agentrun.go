package runtime

import "github.com/tidert/tidert/runtime/pkg/harness"

// Moved to github.com/tidert/tidert/runtime/pkg/harness; these names keep the callers compiling unchanged.
const DefaultOneShotTimeout = harness.DefaultOneShotTimeout

type AgentResult = harness.AgentResult
type AppSecretLookup = harness.AppSecretLookup
type BackgroundNotification = harness.BackgroundNotification
type BackgroundNotifier = harness.BackgroundNotifier
type CredentialResolver = harness.CredentialResolver
type EmergencyCompactor = harness.EmergencyCompactor
type HookSource = harness.HookSource
type MediaGenerator = harness.MediaGenerator
type OneShotInvokeRequest = harness.OneShotInvokeRequest
type OneShotInvokeResult = harness.OneShotInvokeResult
type OneShotInvoker = harness.OneShotInvoker
type PathPolicySource = harness.PathPolicySource
type Recorder = harness.Recorder
type Runner = harness.Runner
type SkillContent = harness.SkillContent
type SubAgentSpec = harness.SubAgentSpec
type ToolDispatcher = harness.ToolDispatcher
type ToolReplayer = harness.ToolReplayer
type LiveToolReplayer = harness.LiveToolReplayer
type ToolInvocation = harness.ToolInvocation
type ToolOutcome = harness.ToolOutcome
type ToolSpecLookup = harness.ToolSpecLookup
type TurnInput = harness.TurnInput
type TurnResult = harness.TurnResult

var ErrOneShotAppNotFound = harness.ErrOneShotAppNotFound
var ErrOneShotDepthExceeded = harness.ErrOneShotDepthExceeded
var ErrOneShotInputInvalid = harness.ErrOneShotInputInvalid
var ErrOneShotInputRequired = harness.ErrOneShotInputRequired
var ErrOneShotInputUnsupported = harness.ErrOneShotInputUnsupported
var ErrOneShotNotOneShotMode = harness.ErrOneShotNotOneShotMode
var ErrOneShotOutputSchemaMismatch = harness.ErrOneShotOutputSchemaMismatch
var ErrTurnSafetyCutoff = harness.ErrTurnSafetyCutoff
var NewAgentRunID = harness.NewAgentRunID
var PingTurnKeepalive = harness.PingTurnKeepalive
var RecorderFromContext = harness.RecorderFromContext
var WithRecorder = harness.WithRecorder
var WithTurnKeepalive = harness.WithTurnKeepalive

type BlobLoader = harness.BlobLoader
