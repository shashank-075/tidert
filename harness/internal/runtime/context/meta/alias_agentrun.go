package meta

import "github.com/tidert/tidert/runtime/pkg/harness"

// Moved to github.com/tidert/tidert/runtime/pkg/harness; these names keep the callers compiling unchanged.
type AgentDirectoryEntry = harness.AgentDirectoryEntry
type AgentManager = harness.AgentManager
type AgentMessenger = harness.AgentMessenger
type AgentSessionInfo = harness.AgentSessionInfo
type AgentSnapshot = harness.AgentSnapshot
type AgentSpawnRequest = harness.AgentSpawnRequest
type AskUserBridge = harness.AskUserBridge
type AskUserRequest = harness.AskUserRequest
type AskUserOutcome = harness.AskUserOutcome
type BackgroundManager = harness.BackgroundManager
type BackgroundStatus = harness.BackgroundStatus
type ClientToolBridge = harness.ClientToolBridge
type ClientToolRequest = harness.ClientToolRequest
type ClientToolResult = harness.ClientToolResult
type EventWaiter = harness.EventWaiter
type FileRef = harness.FileRef
type FunctionBridge = harness.FunctionBridge
type FunctionRequest = harness.FunctionRequest
type FunctionResult = harness.FunctionResult
type KnowledgeHit = harness.KnowledgeHit
type KnowledgeSearcher = harness.KnowledgeSearcher
type LaunchRequest = harness.LaunchRequest
type ModeSwitcher = harness.ModeSwitcher
type SkillEntry = harness.SkillEntry
type SkillLoader = harness.SkillLoader
type SwitchedMode = harness.SwitchedMode

var FairMerge = harness.FairMerge
