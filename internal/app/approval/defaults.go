package approval

import "gosuda.org/dalbang/internal/port"

// Builtin is dalbang's own rules, which every account has and none can
// change: 20 Allow and 20 Ask-first, Grok Bot's cap for each kind. Grok Bot
// publishes no default list, so these are dalbang's. Each names only targets
// its tool's calls carry: files and write_file a path under /home/ubuntu or
// /workspace, browser the domain of the page it loads or acts on, fetch the
// domain of its URL, and the other tools none.
//
// The Allow rules let the work a bot does inside its own computer run once
// Auto Review finds no reason to stop it, and let it read well-known
// references from the server. The Ask-first rules guard what cannot be
// undone or speaks for the person, keys and credentials, the browser's
// signed-in profile, the start-up files the desktop runs, and account and
// payment pages. Ask-first wins, so an account's own Allow rule never
// loosens one of them.
var Builtin = []port.Rule{
	allow("allow-files-workspace", tool("files", port.TargetPath, port.WorkspaceDir)),
	allow("allow-files-home", tool("files", port.TargetPath, port.HomeDir)),
	allow("allow-write-workspace", tool("write_file", port.TargetPath, port.WorkspaceDir)),
	allow("allow-write-home", tool("write_file", port.TargetPath, port.HomeDir)),
	allow("allow-shell", port.RuleScope{Tool: "shell"}),
	allow("allow-computer", port.RuleScope{Tool: port.ComputerToolName}),
	allow("allow-browser", port.RuleScope{Tool: "browser"}),
	allow("allow-generate-image", port.RuleScope{Tool: "generate_image"}),
	allow("allow-fetch-wikipedia", fetch("wikipedia.org")),
	allow("allow-fetch-github", fetch("github.com")),
	allow("allow-fetch-github-content", fetch("githubusercontent.com")),
	allow("allow-fetch-mdn", fetch("developer.mozilla.org")),
	allow("allow-fetch-go", fetch("go.dev")),
	allow("allow-fetch-python-docs", fetch("docs.python.org")),
	allow("allow-fetch-pypi", fetch("pypi.org")),
	allow("allow-fetch-npm", fetch("npmjs.com")),
	allow("allow-fetch-docs-rs", fetch("docs.rs")),
	allow("allow-fetch-crates", fetch("crates.io")),
	allow("allow-fetch-stack-overflow", fetch("stackoverflow.com")),
	allow("allow-fetch-read-the-docs", fetch("readthedocs.io")),

	askFirst("ask-gated", port.RuleScope{Effect: port.EffectGated}),
	askFirst("ask-generate-video", port.RuleScope{Tool: "generate_video"}),
	askFirst("ask-files-ssh", home("files", ".ssh")),
	askFirst("ask-write-ssh", home("write_file", ".ssh")),
	askFirst("ask-files-gnupg", home("files", ".gnupg")),
	askFirst("ask-write-gnupg", home("write_file", ".gnupg")),
	askFirst("ask-files-browser-profile", home("files", ".config/dalbang-chrome")),
	askFirst("ask-write-browser-profile", home("write_file", ".config/dalbang-chrome")),
	askFirst("ask-files-aws", home("files", ".aws")),
	askFirst("ask-files-kube", home("files", ".kube")),
	askFirst("ask-write-bashrc", home("write_file", ".bashrc")),
	askFirst("ask-write-profile", home("write_file", ".profile")),
	askFirst("ask-write-autostart", home("write_file", ".config/autostart")),
	askFirst("ask-write-user-services", home("write_file", ".config/systemd")),
	askFirst("ask-browser-google-sign-in", browse("accounts.google.com")),
	askFirst("ask-browser-google-account", browse("myaccount.google.com")),
	askFirst("ask-browser-apple-account", browse("appleid.apple.com")),
	askFirst("ask-browser-microsoft-account", browse("account.microsoft.com")),
	askFirst("ask-browser-paypal", browse("paypal.com")),
	askFirst("ask-browser-stripe-checkout", browse("checkout.stripe.com")),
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

// home is a scope of tool on name under the desktop user's home.
func home(name port.ToolName, under string) port.RuleScope {
	return tool(name, port.TargetPath, port.HomeDir+"/"+under)
}

func fetch(domain string) port.RuleScope { return tool("fetch", port.TargetDomain, domain) }

func browse(domain string) port.RuleScope { return tool("browser", port.TargetDomain, domain) }
