package settings

import "slices"

// knownSettingsKey reports whether k is a top-level settings key that
// Claude Code documents: in its settings JSON schema or its settings
// reference (snapshot in testdata/schema, Claude Code 2.1.346). Keys
// outside this list are reported as ErrUnknownKey.
func knownSettingsKey(k string) bool {
	keys := []string{
		"$schema", "advisorModel", "agent", "agentPushNotifEnabled", "allowAllClaudeAiMcps",
		"allowClaudeInChromeWithManagedMcp", "allowManagedHooksOnly", "allowManagedMcpServersOnly",
		"allowManagedPermissionRulesOnly", "allowedAdminConsoleOrgUUIDs", "allowedChannelPlugins",
		"allowedHttpHookUrls", "allowedMcpServers", "allowedProviders", "alwaysThinkingEnabled",
		"apiKeyHelper", "appendPlugins", "askUserQuestionTimeout", "attribution", "attributionProject",
		"attributionProjectPolicy", "autoCompactEnabled", "autoCompactWindow", "autoConnectIde",
		"autoContinueAtUsageLimit", "autoInstallIdeExtension", "autoMemoryDirectory",
		"autoMemoryEnabled", "autoMode", "autoScrollEnabled", "autoUpdatesChannel", "availableModels",
		"availableModelsMatch", "awaySummaryEnabled", "awsAuthRefresh", "awsCredentialExport",
		"axScreenReader", "bashEditDiffEnabled", "bashOutputMaxChars", "blockedMarketplaces",
		"browserExternalPageTools", "channelsEnabled", "claudeInChromeDefaultEnabled", "claudeMd",
		"claudeMdExcludes", "cleanupPeriodDays", "companyAnnouncements", "copyFullResponse",
		"copyOnSelect", "crossSessionInbound", "customHeadersHelper", "defaultShell",
		"defaultToAgentsView", "deniedMcpServers", "deniedModels", "desktopMcpServersListScope",
		"desktopSessionCleanupPeriodDays", "dialogExpiry", "diffTool", "disableAgentView",
		"disableAllHooks", "disableArtifact", "disableAutoMode", "disableBrowserExternalNavigation",
		"disableBundledSkills", "disableClaudeAiConnectors", "disableCommandPluginSources",
		"disableDeepLinkRegistration", "disableDesktopLocalSessions", "disableDirectMcpSkills",
		"disableMobileSimulatorTools", "disableRemoteControl", "disableRemotePreviewScripts",
		"disableSideloadFlags", "disableSkillShellExecution", "disableWindowsBashCommandSplit",
		"disableWorkflows", "disabledMcpjsonServers", "editorMode", "effortLevel",
		"emojiCompletionEnabled", "enableAllProjectMcpServers", "enableArtifact", "enableWorkflows",
		"enabledMcpjsonServers", "enabledPlugins", "enforceAnthropicSignIn", "enforceAvailableModels",
		"env", "externalEditorContext", "extraKnownMarketplaces", "fallbackModel", "fastMode",
		"fastModePerSessionOptIn", "feedbackDrafts", "feedbackSurveyRate", "fileCheckpointingEnabled",
		"fileSuggestion", "footerLinksRegexes", "forceLoginGatewayUrl", "forceLoginMethod",
		"forceLoginOrgUUID", "forceRemoteSettingsRefresh", "gatewayInternalNetworks", "gcpAuthRefresh",
		"hooks", "httpHookAllowedEnvVars", "idleCompaction", "includeCoAuthoredBy",
		"includeGitInstructions", "inputNeededNotifEnabled", "isolatePeerMachines", "keybindingFlavor",
		"language", "leftArrowOpensAgents", "managedMcpServers", "managedSourcesBehavior",
		"maxEffortLevel", "maxProseWidth", "minimumVersion", "model", "modelOverrides", "modelPicker",
		"modelPricing", "modelSettings", "otelHeadersHelper", "outputStyle", "parentSettingsBehavior",
		"permissionExplainerEnabled", "permissions", "plansDirectory", "pluginConfigs",
		"pluginSuggestionMarketplaces", "pluginTrustMessage", "policyHelper", "prStatusFooterEnabled",
		"prUrlTemplate", "precomputeCompactionEnabled", "preferredNotifChannel", "prefersReducedMotion",
		"prependPlugins", "processWrapper", "promptCacheTtl", "promptSuggestionEnabled",
		"remoteControlAtStartup", "requireCoworkFullVmSandbox", "requiredMaximumVersion",
		"requiredMinimumVersion", "respectGitignore", "respondToBashCommands", "sandbox",
		"showClearContextOnPlanAccept", "showThinkingSummaries", "showTurnDuration",
		"skillListingBudgetFraction", "skillListingMaxDescChars", "skillOverrides",
		"skipAutoPermissionPrompt", "skipDangerousModePermissionPrompt", "skipWebFetchPreflight",
		"skippedMarketplaces", "skippedPlugins", "spellcheck", "spinnerTipsEnabled",
		"spinnerTipsOverride", "spinnerVerbs", "sshConfigs", "sshHostAllowlist", "sshHostCommands",
		"statusLine", "strictKnownMarketplaces", "strictPluginOnlyCustomization",
		"subagentPromptCacheTtl", "subagentStatusLine", "switchModelsOnFlag", "syncClaudeAiPlugins",
		"syncClaudeAiSkills", "syntaxHighlightingDisabled", "taskOutputMaxChars", "teammateDefaultModel",
		"teammateMode", "terminalProgressBarEnabled", "terminalTitleFromRename", "theme", "timeFormat",
		"timeZone", "tui", "ultracode", "useAutoModeDuringPlan", "verbose", "viewMode",
		"vimInsertModeRemaps", "voice", "voiceEnabled", "wheelScrollAccelerationEnabled",
		"workflowKeywordTriggerEnabled", "workflowSizeGuideline", "worktree",
		"wslInheritsWindowsSettings",
	}
	_, ok := slices.BinarySearch(keys, k)
	return ok
}
