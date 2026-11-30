package web

import copytext "github.com/winsznx/understudy/internal/copy"

// Static screen copy, word for word from PRD section 10 where the PRD
// gives the words. Status sentences are rendered by internal/copy and
// arrive pre-filled in the view types; only the words that never change
// live here. Backticks mark inline code and double asterisks mark a button
// name, both turned into markup by inlineHTML.
const (
	// 10.1 Sign in.
	textSignInTitle   = "Sign in"
	textSignInDefault = "Open the sign-in link that `understudy login` printed. Links work once and expire after 10 minutes."
	textSignInExpired = "That sign-in link has expired. Run `understudy login` on the keeper again."
	textSignInCommand = "sprite exec -s understudy-keeper -- understudy login"
	textSignInUsed    = "That sign-in link was already used."

	// 10.2 Setup.
	textSetupLoading     = "Checking your connectors…"
	textSetupAllGood     = "Everything Understudy needs is connected."
	textSetupGoToSprites = "Go to your Sprites"
	textSetupPushoverKey = "Your Pushover user key (from pushover.net, not the app token)"
	textSetupSendTest    = "Send test notification"
	textSetupTestSent    = "Sent. Check your phone."
	textSetupCheckAgain  = "Check connectors again"
	textSetupNoPolicy    = "A connector with no access policy refuses every Sprite, so each one needs a policy that includes this keeper."
	textSetupBothMatch   = "A policy that sets both a name prefix and labels only matches a Sprite that has both."
	textSetupSetUp       = "Set up %s"
	textSetupFix         = "Fix %s"
	textCheckedAt        = "Checked at"
	textOptional         = "optional"
	textPushoverTitle    = "Phone notifications"
	textPushoverKeyIsSet = "A key is saved. Enter a new one only to replace it."

	textConnOK         = "connected and allowed"
	textConnMissing    = "not set up"
	textConnNotAllowed = "set up but this Sprite isn't allowed"
	textConnTestFailed = "test call failed"
	textConnOptional   = "optional, not set up"

	// 10.3 Board.
	textHeroTitle    = "When your Sprite stops answering, your work moves to a standby."
	textHeroBody     = "Understudy saves your Sprite's files to Box every 30 seconds and keeps a standby Sprite asleep. If your Sprite freezes, it moves your files, services and Claude Code session onto the standby and tells you on your phone."
	textWatchASprite = "Watch a Sprite"
	textBoardEmpty   = "No Sprites watched yet. Pick a Sprite and Understudy will save its files and build a standby for it."
	textBoardLoading = "Loading your Sprites…"
	textBoardTitle   = "Your Sprites"
	textStepInNow    = "Step in now"
	textKeepWaiting  = "Keep waiting"
	textOpenIncident = "Open incident"
	textFlyStatus    = "Fly status page"
	textFlyStatusURL = "https://status.flyio.net/"
	textNeedsSetup   = "%s Finish Setup first."

	// 10.4 Watch a Sprite (picker).
	textPickerLoading      = "Loading the Sprites in your org…"
	textPickerEmpty        = "No Sprites to watch. Create one with `sprite create`, then come back."
	textPickerSaveBefore   = "Save every"
	textPickerSaveAfter    = "seconds"
	textPickerWhenLegend   = "When it stops answering:"
	textPickerOnItsOwn     = "Step in on its own"
	textPickerAskFirst     = "Ask me first"
	textPickerSkip         = "Also skip these folders (one per line)"
	textPickerRehearse     = "Rehearse:"
	textPickerDaily        = "daily, on days it was used"
	textPickerWeekly       = "weekly"
	textPickerManual       = "only when I ask"
	textPickerWatch        = "Watch %s"
	textPickerChoose       = "Pick a Sprite"
	textPickerCreated      = "created %s"
	textPickerIntervalHint = "Between 15 and 300 seconds."
	textCancel             = "Cancel"

	// 10.5 Sprite detail.
	textRunRehearsal    = "Run a rehearsal"
	textStopWatching    = "Stop watching"
	textTimeline        = "Timeline"
	textTimelineEmpty   = "Nothing has happened yet."
	textSignals         = "Signals"
	textSignalsEmpty    = "No heartbeats in the last hour."
	textSaves           = "Saves"
	textSavesEmpty      = "No saves yet."
	textStandby         = "Standby"
	textRehearsals      = "Rehearsals"
	textRehearsalsEmpty = "No rehearsals yet."
	textNeverCopied     = "Never copied"
	textNeverCopiedNone = "Nothing skipped."
	textRedacted        = "Redacted from transcripts"
	textSpriteSettings  = "Settings for this Sprite"
	textAllowPaths      = "Copy these paths even if they look like secrets (one per line)"
	textAllowWarning    = "Files in these paths are copied to Box even when the secret scanner flags them."
	textSave            = "Save"
	textSaved           = "Saved."
	textNotYet          = "Not yet"
	textOpenInBox       = "Open in Box"
	textColKind         = "Kind"
	textColFiles        = "Files"
	textColSize         = "Size"
	textColTime         = "Time"
	textColStatus       = "Status"
	textColName         = "Name"
	textColState        = "State"
	textColPackages     = "Packages installed"
	textColRefreshed    = "Last refreshed"
	textColReason       = "Why"
	textStopTitle       = "Stop watching %s?"
	textStopBody        = "Understudy removes its helper and the understudy-watched label. The standby and the saves in Box are kept unless you type a name below."
	textStopStandby     = "To also delete the standby, type its name: %s"
	textStopSaves       = "To also delete the saves in Box, type the Sprite's name: %s"
	textStopMismatch    = "Type %s exactly, or leave the box empty to keep it."

	// 10.6 Stepping in.
	textSteppingIn = "Moving %s to %s"
	textStepState  = "Step %d of %d"

	// 10.7 Incident.
	textIncidentTitle     = "%s froze"
	textIncidentLede      = "%s stopped answering at"
	textWhatHappened      = "What happened"
	textCarriedOver       = "Carried over"
	textNotCarriedOver    = "Not carried over"
	textReportDraft       = "Report draft"
	textDraftedByOllama   = "Drafted by Ollama Cloud."
	textDraftedByTemplate = "Drafted from a template, because Ollama Cloud didn't answer."
	textDraftedByOther    = "Drafted by %s."
	textCopyReport        = "Copy report"
	textCopied            = "Copied."
	textPostToForum       = "Post to the Fly forum…"
	textDownloadIncident  = "Download INCIDENT.md"
	textPostConfirm       = "Post this to community.fly.io in Questions / Help as %s?"
	textPostAsYou         = "your forum account"
	textPost              = "Post"
	textPosted            = "Posted:"
	textForumNotConnected = "The Discourse connector isn't set up, so copy the report and post it yourself in"
	textForumLink         = "Questions / Help on community.fly.io"
	textForumURL          = "https://community.fly.io/c/questions-and-help/11"
	textOldSprite         = "The old Sprite"

	// 10.8 Rehearsal result.
	textRehearsalTitle = "Rehearsal for %s"
	textDifferences    = "Differences"
	textPath           = "Path"
	textWhatDiffers    = "What differs"
	textBackTo         = "Back to %s"

	// 10.9 Demo.
	textDemoTitle  = "Demo Sprites"
	textDemoBanner = "Live demo board. These are test Sprites the Understudy team freezes on purpose to show what happens."
	textDemoEmpty  = "No demo Sprites are running right now."

	// 10.10 Settings.
	textSettings            = "Settings"
	textPushoverUserKey     = "Pushover user key"
	textPushoverKeyNotSet   = "Not set"
	textSettingsPushoverSet = "Current key: %s"
	textPushoverReplace     = "Replace it (leave empty to keep the current key)"
	textQuietHours          = "Quiet hours (no non-urgent notifications)"
	textQuietFrom           = "From"
	textQuietTo             = "To"
	textDefaultInterval     = "Default save interval, in seconds"
	textNeverCopyDefaults   = "Never copied on any Sprite (built in, can't be removed)"
	textNeverCopyExtra      = "Also never copy (one pattern per line)"
	textBoxRoot             = "Box root folder name"
	textReportModel         = "Report model"
	textKeeperBackups       = "Keeper backups: last backed up to Box %s"
	textKeeperBackupsNone   = "Keeper backups: not backed up to Box yet"
	textSaveSettings        = "Save settings"

	// 10.11 Error pages.
	textNotFound       = "Nothing here. Go to your Sprites."
	textNotFoundLink   = "Go to your Sprites"
	textSessionExpired = "You've been signed out. Run `understudy login` on the keeper to get a new link."
	textStarting       = "Understudy is waking up (about 2 seconds)."
	textPageError      = "Understudy couldn't load this page: %s Reload to try again."

	// Navigation.
	textNavSprites = "Sprites"
	textNavSetup   = "Setup"
	textNavSignOut = "Sign out"
	textSkipLink   = "Skip to content"
	textNavDemo    = "Live demo"
	textNavAbout   = "What is Understudy"
	textNavGitHub  = "GitHub"
	textGitHubURL  = "https://github.com/winsznx/understudy"

	// JSON error messages.
	textErrUnauthorized = "Sign in first: run `understudy login` on the keeper and open the link it prints."
	textErrCSRF         = "This request is missing its security token. Reload the page and try again."
	textErrRateLimited  = "Too many requests. Wait a moment and try again."
	textErrTooLarge     = "The request body is larger than 1 MiB."
	textErrBadJSON      = "The request body isn't valid JSON for this route."
	textErrNotFound     = "Nothing here."
	textErrSignature    = "The request signature is missing or doesn't match this Sprite's key."
	textErrInternal     = "Something went wrong inside Understudy. The keeper's log has the details."
	textErrInterval     = "The save interval must be between 15 and 300 seconds."
	textErrPickSprite   = "Pick a Sprite to watch."
	textErrConfirmToken = "That confirmation has expired. Open the post dialog again."
)

// templateText is the copy templates reach with {{text "Key"}}.
var templateText = map[string]string{
	"AllowPaths":          textAllowPaths,
	"AllowWarning":        textAllowWarning,
	"BackTo":              textBackTo,
	"BoardEmpty":          textBoardEmpty,
	"BoardLoading":        textBoardLoading,
	"BoardTitle":          textBoardTitle,
	"BoxRoot":             textBoxRoot,
	"Cancel":              textCancel,
	"CarriedOver":         textCarriedOver,
	"CheckedAt":           textCheckedAt,
	"ColFiles":            textColFiles,
	"ColKind":             textColKind,
	"ColName":             textColName,
	"ColPackages":         textColPackages,
	"ColReason":           textColReason,
	"ColRefreshed":        textColRefreshed,
	"ColSize":             textColSize,
	"ColState":            textColState,
	"ColStatus":           textColStatus,
	"ColTime":             textColTime,
	"Copied":              textCopied,
	"CopyReport":          textCopyReport,
	"DefaultInterval":     textDefaultInterval,
	"DemoBanner":          textDemoBanner,
	"DemoEmpty":           textDemoEmpty,
	"DemoTitle":           textDemoTitle,
	"Differences":         textDifferences,
	"DownloadIncident":    textDownloadIncident,
	"FlyStatus":           textFlyStatus,
	"FlyStatusURL":        textFlyStatusURL,
	"ForumLink":           textForumLink,
	"ForumNotConnected":   textForumNotConnected,
	"ForumURL":            textForumURL,
	"HeroBody":            textHeroBody,
	"HeroTitle":           textHeroTitle,
	"IncidentLede":        textIncidentLede,
	"IncidentTitle":       textIncidentTitle,
	"KeepWaiting":         textKeepWaiting,
	"GitHubURL":           textGitHubURL,
	"NavAbout":            textNavAbout,
	"NavDemo":             textNavDemo,
	"NavGitHub":           textNavGitHub,
	"NavSetup":            textNavSetup,
	"NavSignOut":          textNavSignOut,
	"NavSprites":          textNavSprites,
	"NeverCopied":         textNeverCopied,
	"NeverCopiedNone":     textNeverCopiedNone,
	"NeverCopyDefaults":   textNeverCopyDefaults,
	"NeverCopyExtra":      textNeverCopyExtra,
	"NotCarriedOver":      textNotCarriedOver,
	"NotYet":              textNotYet,
	"OldSprite":           textOldSprite,
	"OpenInBox":           textOpenInBox,
	"OpenIncident":        textOpenIncident,
	"Optional":            textOptional,
	"Path":                textPath,
	"PickerAskFirst":      textPickerAskFirst,
	"PickerChoose":        textPickerChoose,
	"PickerCreated":       textPickerCreated,
	"PickerDaily":         textPickerDaily,
	"PickerEmpty":         textPickerEmpty,
	"PickerIntervalHint":  textPickerIntervalHint,
	"PickerLoading":       textPickerLoading,
	"PickerManual":        textPickerManual,
	"PickerOnItsOwn":      textPickerOnItsOwn,
	"PickerRehearse":      textPickerRehearse,
	"PickerSaveAfter":     textPickerSaveAfter,
	"PickerSaveBefore":    textPickerSaveBefore,
	"PickerSkip":          textPickerSkip,
	"PickerWatch":         textPickerWatch,
	"PickerWeekly":        textPickerWeekly,
	"PickerWhenLegend":    textPickerWhenLegend,
	"Post":                textPost,
	"PostToForum":         textPostToForum,
	"Posted":              textPosted,
	"PushoverKeyIsSet":    textPushoverKeyIsSet,
	"PushoverKeyNotSet":   textPushoverKeyNotSet,
	"PushoverReplace":     textPushoverReplace,
	"PushoverTitle":       textPushoverTitle,
	"PushoverUserKey":     textPushoverUserKey,
	"QuietFrom":           textQuietFrom,
	"QuietHours":          textQuietHours,
	"QuietTo":             textQuietTo,
	"Redacted":            textRedacted,
	"RehearsalTitle":      textRehearsalTitle,
	"Rehearsals":          textRehearsals,
	"RehearsalsEmpty":     textRehearsalsEmpty,
	"ReportDraft":         textReportDraft,
	"ReportModel":         textReportModel,
	"RunRehearsal":        textRunRehearsal,
	"Save":                textSave,
	"SaveSettings":        textSaveSettings,
	"Saved":               textSaved,
	"Saves":               textSaves,
	"SavesEmpty":          textSavesEmpty,
	"ScanMode":            copytext.ScanModeLine,
	"Settings":            textSettings,
	"SettingsPushoverSet": textSettingsPushoverSet,
	"SetupAllGood":        textSetupAllGood,
	"SetupBothMatch":      textSetupBothMatch,
	"SetupCheckAgain":     textSetupCheckAgain,
	"SetupGoToSprites":    textSetupGoToSprites,
	"SetupLoading":        textSetupLoading,
	"SetupNoPolicy":       textSetupNoPolicy,
	"SetupPushoverKey":    textSetupPushoverKey,
	"SetupSendTest":       textSetupSendTest,
	"SetupTestSent":       textSetupTestSent,
	"SignInTitle":         textSignInTitle,
	"Signals":             textSignals,
	"SignalsEmpty":        textSignalsEmpty,
	"SkipLink":            textSkipLink,
	"SpriteSettings":      textSpriteSettings,
	"Standby":             textStandby,
	"StepInNow":           textStepInNow,
	"StepOf":              textStepState,
	"SteppingIn":          textSteppingIn,
	"StopBody":            textStopBody,
	"StopMismatch":        textStopMismatch,
	"StopSaves":           textStopSaves,
	"StopStandby":         textStopStandby,
	"StopTitle":           textStopTitle,
	"StopWatching":        textStopWatching,
	"Timeline":            textTimeline,
	"TimelineEmpty":       textTimelineEmpty,
	"WatchASprite":        textWatchASprite,
	"WhatDiffers":         textWhatDiffers,
	"WhatHappened":        textWhatHappened,
}
