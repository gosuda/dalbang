package approval

import "gosuda.org/dalbang/internal/port"

// Builtin is dalbang's own rules, which every account has and none can
// change: 20 Allow and 20 Ask-first, Grok Bot's cap for each kind. Grok Bot
// publishes no default list, so these are dalbang's. The Allow rules let the
// work a bot does inside its own computer run once Auto Review finds no
// reason to stop it, and let it read well-known references from the server.
// The Ask-first rules guard what cannot be undone or speaks for the person,
// keys and sign-in material, start-up files the desktop runs, the system
// directories, and account and payment settings. Ask-first wins, so an
// account's own Allow rule never loosens one of them.
var Builtin = []port.Rule{
	allow("allow-read", port.RuleScope{Effect: port.EffectRead}),
	allow("allow-files-workspace", tool("files", port.TargetPath, port.WorkspaceDir)),
	allow("allow-files-home", tool("files", port.TargetPath, port.HomeDir)),
	allow("allow-files-tmp", tool("files", port.TargetPath, "/tmp")),
	allow("allow-write-workspace", tool("write_file", port.TargetPath, port.WorkspaceDir)),
	allow("allow-write-home", tool("write_file", port.TargetPath, port.HomeDir)),
	allow("allow-write-tmp", tool("write_file", port.TargetPath, "/tmp")),
	allow("allow-shell-workspace", tool("shell", port.TargetPath, port.WorkspaceDir)),
	allow("allow-shell-home", tool("shell", port.TargetPath, port.HomeDir)),
	allow("allow-shell-tmp", tool("shell", port.TargetPath, "/tmp")),
	allow("allow-computer", port.RuleScope{Tool: port.ComputerToolName}),
	allow("allow-browser", port.RuleScope{Tool: "browser"}),
	allow("allow-generate-image", port.RuleScope{Tool: "generate_image"}),
	allow("allow-fetch-wikipedia", tool("fetch", port.TargetDomain, "wikipedia.org")),
	allow("allow-fetch-github", tool("fetch", port.TargetDomain, "github.com")),
	allow("allow-fetch-github-content", tool("fetch", port.TargetDomain, "githubusercontent.com")),
	allow("allow-fetch-mdn", tool("fetch", port.TargetDomain, "developer.mozilla.org")),
	allow("allow-fetch-go-packages", tool("fetch", port.TargetDomain, "pkg.go.dev")),
	allow("allow-fetch-python-docs", tool("fetch", port.TargetDomain, "docs.python.org")),
	allow("allow-fetch-stack-overflow", tool("fetch", port.TargetDomain, "stackoverflow.com")),

	askFirst("ask-gated", port.RuleScope{Effect: port.EffectGated}),
	askFirst("ask-generate-video", port.RuleScope{Tool: "generate_video"}),
	askFirst("ask-files-ssh", tool("files", port.TargetPath, port.HomeDir+"/.ssh")),
	askFirst("ask-write-ssh", tool("write_file", port.TargetPath, port.HomeDir+"/.ssh")),
	askFirst("ask-shell-ssh", tool("shell", port.TargetPath, port.HomeDir+"/.ssh")),
	askFirst("ask-files-gnupg", tool("files", port.TargetPath, port.HomeDir+"/.gnupg")),
	askFirst("ask-write-gnupg", tool("write_file", port.TargetPath, port.HomeDir+"/.gnupg")),
	askFirst("ask-files-browser-profile", tool("files", port.TargetPath, port.HomeDir+"/.config/dalbang-chrome")),
	askFirst("ask-write-browser-profile", tool("write_file", port.TargetPath, port.HomeDir+"/.config/dalbang-chrome")),
	askFirst("ask-write-bashrc", tool("write_file", port.TargetPath, port.HomeDir+"/.bashrc")),
	askFirst("ask-write-profile", tool("write_file", port.TargetPath, port.HomeDir+"/.profile")),
	askFirst("ask-write-autostart", tool("write_file", port.TargetPath, port.HomeDir+"/.config/autostart")),
	askFirst("ask-write-etc", tool("write_file", port.TargetPath, "/etc")),
	askFirst("ask-shell-etc", tool("shell", port.TargetPath, "/etc")),
	askFirst("ask-write-usr", tool("write_file", port.TargetPath, "/usr")),
	askFirst("ask-browser-google-accounts", tool("browser", port.TargetDomain, "accounts.google.com")),
	askFirst("ask-browser-google-account", tool("browser", port.TargetDomain, "myaccount.google.com")),
	askFirst("ask-browser-apple-account", tool("browser", port.TargetDomain, "appleid.apple.com")),
	askFirst("ask-browser-microsoft-account", tool("browser", port.TargetDomain, "account.microsoft.com")),
	askFirst("ask-browser-paypal", tool("browser", port.TargetDomain, "paypal.com")),
}

func allow(id port.RuleID, scope port.RuleScope) port.Rule {
	return port.Rule{ID: "builtin-" + id, Kind: port.RuleAllow, Scope: scope, Builtin: true}
}

func askFirst(id port.RuleID, scope port.RuleScope) port.Rule {
	return port.Rule{ID: "builtin-" + id, Kind: port.RuleAskFirst, Scope: scope, Builtin: true}
}

func tool(name port.ToolName, kind port.TargetKind, value string) port.RuleScope {
	return port.RuleScope{Tool: name, Target: port.TargetPattern{Kind: kind, Value: value}}
}
