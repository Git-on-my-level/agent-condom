package cli

import (
	"fmt"
	"strings"
)

const rootHelp = `acdm: ask before risky actions; a judge or your human decides.

Usage: acdm <command> [options]

Ask:
  ask       Submit a decision request and wait for the answer
  await     Wait for the answer to a pending ask
  reply     Reply to a Desk follow-up without closing the ask
  withdraw  Cancel an open ask

Answer (front-door agent only):
  inbox     List open asks delivered to this node's inbox
  resolve   Record the human's answer to an ask

Observe:
  status    Show queue counts and the oldest open ask
  report    Summarize one day's asks and auto-answers
  mine      Inspect usage trends and delivery health in local SQLite
  doctor    Check config, executables and node health
  version   Print the acdm version

Operate:
  update    Inspect or update the installed CLI
  init      Write starter config and a node identity
  serve     Run the node daemon in the foreground
  service   Manage the background service
  mode      Set a project to off, shadow or live
  rule      Add, list or expire standing precedents
  callback  Retry or drop a failed callback
  mcp       Run the MCP server or print client setup

Test policy:
  eval      Dry-run one judgment; writes nothing
  replay    Leak-test a policy against recorded asks

Deprecated:
  submit    Alias for ask --no-wait

Output is one line of JSON; --text prints a readable form. Errors are one JSON
line on stderr. Commands that call a node accept --url URL or $ACDM_URL.
Config: $ACDM_HOME, else ./node.toml, else ~/.config/acdm.

Run acdm help <command> for syntax and an example.
`

const envelopeTemplate = `{"idempotency_key":"repo:task:hash","project":"default","question":"What exactly should be approved, on which system, with what effect?","recommendation":"The option you suggest, and why.","default":"Hold. The safe outcome if nobody answers.","evidence":{"blast_radius":"What breaks and how to roll back.","command":"The exact command to run."}}`

// leafHelp maps a command path to its help. The first line is the syntax that
// usage errors repeat.
var leafHelp = map[string]string{
	"update": `Usage: acdm update status | now [--check] | policy auto|notify|off

Status reads local state. Use now --check to query GitHub without installing.
Writable stable releases update in the background once per UTC day by default.
Notify checks for releases and warns on a later terminal invocation. Off stops
background checks. ACDM_UPDATE_POLICY overrides ACDM_AUTO_UPDATE and saved policy.

Example:
  acdm update now --check
`,
	"update status": `Usage: acdm update status

Print the resolved path, SHA-256, policy and local update history offline.

Example:
  acdm update status
`,
	"update now": `Usage: acdm update now [--check]

Install a newer stable release. --check only queries GitHub.

Example:
  acdm update now --check
`,
	"update policy": `Usage: acdm update policy auto|notify|off

Save the background update policy for this user.

Example:
  acdm update policy notify
`,
	"ask": `Usage: acdm ask (--file FILE | FILE | --template) [--wait DURATION | --no-wait]

Submit a JSON envelope and wait for the decision. FILE - reads stdin.

  --template       print a valid envelope to fill in, and submit nothing
  --wait DURATION  how long to wait (default 25s)
  --no-wait        return on admission; exit 0 then is NOT approval
  --url URL        node URL (default $ACDM_URL, else the local node)
  --token-env VAR  variable with the HTTP intake token (default ACDM_TOKEN);
                   if set, the URL must be a node's HTTP intake listener

Envelope fields:
  idempotency_key  required; stable per action, e.g. repo:task:hash
  project          required; "default" unless configured otherwise
  question         required; self-contained, one decision
  recommendation   the option you suggest, and why
  default          the safe outcome if nobody answers
  evidence         object: cost, blast_radius, command, links
  attachments, dashboard_links, visuals, items
                   optional Desk context; see the envelope reference

Exit: 0 answered (follow the decision), 3 bounced (fix judged.missing),
4 pending, 5 node unreachable, 6 shadow mode, 1 no decision, 2 usage.

Example:
  acdm ask --template > ask.json   # edit it, then:
  acdm ask --file ask.json --wait 25s
`,
	"submit": `Usage: acdm submit (--file FILE | FILE) [--wait DURATION]

Deprecated: use acdm ask --no-wait. Prints "status":"admitted_pending" and
exits 0 once the ask is stored. That is not approval.

  --wait DURATION  wait for the decision, as acdm ask does
  --url URL        node URL (default $ACDM_URL, else the local node)
  --token-env VAR  variable with the HTTP intake token (default ACDM_TOKEN);
                   if set, the URL must be a node's HTTP intake listener

Example:
  acdm ask --file ask.json --no-wait
`,
	"await": `Usage: acdm await ID [--wait DURATION]

Wait for a pending ask to close. Exit codes match acdm ask.

  --wait DURATION  how long to wait (default 25s)
  --url URL        node URL (default $ACDM_URL, else the local node)
  --token-env VAR  variable with the HTTP intake token (default ACDM_TOKEN);
                   if set, the URL must be a node's HTTP intake listener

Example:
  acdm await my-node-01J9Z --wait 25s
`,
	"reply": `Usage: acdm reply ID --text TEXT [--version N]

Post an agent reply to the open Desk thread and return it to the human.

  --version N  require this thread version from the follow-up callback
  --url URL    node URL (default $ACDM_URL, else the local node)

Example:
  acdm reply my-node-01J9Z --text "The change is reversible." --version 2
`,
	"withdraw": `Usage: acdm withdraw ID [--reason TEXT]

Cancel an open ask and withdraw its deliveries.

  --reason TEXT  why the ask is no longer needed
  --url URL      node URL (default $ACDM_URL, else the local node)

Example:
  acdm withdraw my-node-01J9Z --reason "superseded"
`,
	"inbox": `Usage: acdm inbox [--all] [--hook]

List open asks delivered to this node's inbox as a JSON array, oldest first.
Items contain answer tokens: only the human's front-door agent may read them.
Items are local files, so run this on the node's host. Closed asks are removed.

  --all      include notices
  --hook     print a token-free text summary, or nothing when empty
  --text     print readable packets
  --url URL  node asked which items have closed (default $ACDM_URL)

Example:
  acdm inbox --text
`,
	"resolve": `Usage: acdm resolve ID [--token TOKEN] (--choice CHOICE | --text TEXT)

Record the human's answer. Never resolve your own asks.

  --token TOKEN      answer token (default $ACDM_ANSWER_TOKEN)
  --choice CHOICE    selected choice
  --text TEXT        decision text (alias --decision)
  --by NAME          who answered
  --remember RULE    precedent to store (default: this decision)
  --remember-days N  precedent lifetime
  --allow-one-time   override one-time approval refusal on explicit --remember
  --no-remember      store no precedent
  --url URL          node URL (default $ACDM_URL, else the local node)

Here --text is the answer; use --output text for readable output.

Example:
  acdm resolve my-node-01J9Z --token TOKEN --choice approve --by Alex
`,
	"status": `Usage: acdm status [--fleet]

Show queue counts, the age of the oldest open ask and dead callbacks.

  --fleet    query every configured peer (needs local config)
  --url URL  node URL (default $ACDM_URL, else the local node)

Example:
  acdm status
`,
	"mine": `Usage: acdm mine [--days 30] [--project NAME] [--db PATH] [--text | --json]

Read a local SQLite snapshot, even while the node is running. No network
connection is needed. The default output is one JSON object.

  --days N        rolling days since intake (default 30, 0 for all time)
  --project NAME  restrict asks and deliveries to one project
  --db PATH       use this database instead of data_dir/acdm.sqlite from node.toml
  --text          print summary tables

Weeks use UTC intake dates. The funnel counts live escalations. Judge latency
runs from intake to judgment, human and withdrawal waits from judgment to close.
Active alerts are always node-wide.

Example:
  acdm mine --days 60 --project default --text
`,
	"report": `Usage: acdm report [--date YYYY-MM-DD] [--limit N | --all]

Summarize one UTC day: intake, outcomes, withdrawals and auto-answers.

  --date DATE  day to report (default today)
  --limit N    newest auto-answers to list (default 20)
  --all        list every auto-answer with its full record
  --url URL    node URL (default $ACDM_URL, else the local node)

Example:
  acdm report --date 2026-01-31
`,
	"doctor": `Usage: acdm doctor [--all]

Check config, executables and the local node. Read-only. Prints counts and
the checks that need attention. Exit 1 when a check failed.

  --all   include passing checks
  --text  print one line for each check

Example:
  acdm doctor --text
`,
	"version": `Usage: acdm version

Print the acdm version.

Example:
  acdm version
`,
	"init": `Usage: acdm init [--name NAME] [--dir DIR]

Write node.toml, config.toml and a node identity. Never overwrites files.
Prints the next steps as text; --json prints the created paths.

  --name NAME  node name, a DNS label (default node)
  --dir DIR    destination (default: the config home)

Example:
  acdm init --name my-laptop
`,
	"serve": `Usage: acdm serve

Run the node daemon in the foreground until interrupted.

Example:
  acdm serve
`,
	"service": `Usage: acdm service install|uninstall|status [--print]

Manage the background service (launchd or systemd --user).

  --print  show the unit and commands without writing or running anything

Example:
  acdm service install --print
`,
	"mode": `Usage: acdm mode PROJECT off|shadow|live

Set this node's mode for a project. Set live only with the human's approval.

  --url URL  node URL (default $ACDM_URL, else the local node)

Example:
  acdm mode default shadow
`,
	"rule": `Usage: acdm rule add|list|expire

Manage standing precedents the judge applies.

  acdm rule add --text TEXT [--project PROJECT] [--classes A,B]
  acdm rule list
  acdm rule expire ID

Example:
  acdm rule list
`,
	"rule add": `Usage: acdm rule add --text TEXT [--project PROJECT] [--classes A,B]

Add a standing precedent.

  --text TEXT        the rule
  --project PROJECT  project it applies to (default "default")
  --classes A,B      class names it covers
  --question TEXT    exact question answered
  --words TEXT       exact verbatim human words
  --status STATUS    in_force (default) or conditional
  --condition TEXT   condition for a conditional precedent
  --by NAME          author
  --expires DATE     YYYY-MM-DD, UTC
  --allow-one-time   override one-time approval refusal
  --url URL          node URL (default $ACDM_URL, else the local node)

Here --text is the rule; use --output text for readable output.

Example:
  acdm rule add --text "Staging rebuilds may proceed" --by Alex
`,
	"rule list": `Usage: acdm rule list

List standing precedents as a JSON array.

  --url URL  node URL (default $ACDM_URL, else the local node)

Example:
  acdm rule list
`,
	"rule expire": `Usage: acdm rule expire ID

Expire a standing precedent now.

  --url URL  node URL (default $ACDM_URL, else the local node)

Example:
  acdm rule expire RULE_ID
`,
	"callback": `Usage: acdm callback retry|drop ID

Retry or drop a dead callback.

  --url URL  node URL (default $ACDM_URL, else the local node)

Example:
  acdm callback retry my-node-01J9Z:closed
`,
	"mcp": `Usage: acdm mcp [config | serve]

Run the MCP server on stdio. It offers ask, status and withdraw tools.

  acdm mcp config [--client NAME]  print client setup
  acdm mcp serve ...               run the HTTP gateway for remote workers

  --url URL  node URL (default $ACDM_URL, else the local node)

Example:
  acdm mcp config --client codex
`,
	"mcp config": `Usage: acdm mcp config [--client NAME]

Print the command or config that connects a client to acdm. The output is text
to paste; --json prints an object keyed by client.

  --client NAME  claude-code, codex, amp, cursor, opencode, gemini or json
                 (default: all)

Example:
  acdm mcp config --client claude-code
`,
	"mcp serve": `Usage: acdm mcp serve --origin HTTPS_ORIGIN --token-file FILE [--listen ADDR]

Run the HTTP MCP gateway for remote workers, behind a same-host HTTPS proxy.

  --origin URL       external HTTPS origin
  --token-file FILE  private file with the worker bearer token
  --listen ADDR      loopback listener (default 127.0.0.1:7466)

Example:
  acdm mcp serve --origin https://acdm.example.com --token-file worker-token
`,
	"eval": `Usage: acdm eval --file FILE [--no-judge] [--judge-raw FILE]

Judge one envelope with the local config. Writes nothing. FILE - reads stdin.

  --no-judge        skip the external judge
  --judge-raw FILE  use recorded raw judge output

Example:
  acdm eval --file ask.json
`,
	"replay": `Usage: acdm replay [--corpus PATH] [--config FILE] [--rejudge] [--fail-on-leak]
                   [--concurrency N] [--limit N] [--include-entries]

Compare a candidate policy with recorded decisions.

  --corpus PATH      JSONL file or directory (default: corpus_dir in node.toml)
  --config FILE      candidate config (default: the current config)
  --rejudge          run the candidate's judge and report progress on stderr
  --concurrency N    maximum simultaneous evaluations (default: 1)
  --limit N          replay the first N entries across files (default: 0 for all)
  --include-entries  include per-entry decisions, reasoning and latency in JSON
  --fail-on-leak     exit 2 when a leak is found
  --text             print a table

Example:
  acdm replay --corpus corpus/ --config candidate.toml --fail-on-leak
`,
}

// topicHelp returns the help for a command path, or its parent's when the
// path has none of its own ("service install"). An empty topic is the root.
func topicHelp(topic string) (string, bool) {
	if topic == "" {
		return rootHelp, true
	}
	if text, ok := leafHelp[topic]; ok {
		return text, true
	}
	if topic == "service install" || topic == "service uninstall" || topic == "service status" {
		return leafHelp["service"], true
	}
	return "", false
}

func usageLine(topic string) string {
	text, _ := topicHelp(topic)
	line, _, _ := strings.Cut(text, "\n")
	return strings.TrimPrefix(line, "Usage: ")
}

func (c *command) help(args []string) (int, error) {
	var words []string
	all := false
	for _, arg := range args {
		switch arg {
		case "--all":
			all = true
		case "--json", "--text", "-h", "--help":
		default:
			if strings.HasPrefix(arg, "-") {
				return 2, fmt.Errorf("unknown flag %s", arg)
			}
			words = append(words, arg)
		}
	}
	if all {
		return 0, c.json(leafHelp)
	}
	topic := strings.Join(words, " ")
	text, ok := topicHelp(topic)
	if !ok {
		return 2, fmt.Errorf("unknown command %q", topic)
	}
	_, err := fmt.Fprint(c.Out, text)
	return 0, err
}
