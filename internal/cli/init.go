package cli

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/peer"
)

var nodeName = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

// lookPath finds judge CLIs for the starter config. Tests replace it.
var lookPath = exec.LookPath

// starterJudge is a judge CLI the starter config offers as a commented-out
// [[judge.chain]] block. Argv must stay read-only: tools and sandboxes off.
type starterJudge struct {
	name    string
	note    string
	argv    []string
	timeout string
}

var starterJudges = []starterJudge{
	{
		name:    "claude",
		note:    "Claude Code with the haiku model: fast and cheap, a good first choice.",
		argv:    []string{"claude", "-p", "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--model", "haiku"},
		timeout: "90s",
	},
	{
		name:    "codex",
		note:    "Codex CLI in a read-only sandbox.",
		argv:    []string{"codex", "exec", "--sandbox", "read-only", "--skip-git-repo-check", "--ephemeral", "-"},
		timeout: "120s",
	},
	{
		name:    "ollama",
		note:    "Local model via Ollama. Any model that follows JSON instructions works; bigger is better.",
		argv:    []string{"ollama", "run", "llama3.1:8b"},
		timeout: "60s",
	},
}

func (c *command) init(args []string) (int, error) {
	flags := c.flags("init")
	name := flags.String("name", "node", "node name")
	dir := flags.String("dir", "", "destination directory")
	if err := c.parse(flags, args, 0, 0); err != nil {
		return 2, err
	}
	if !nodeName.MatchString(*name) {
		return 2, errors.New("node name must be a DNS label")
	}

	nodePath, configPath := c.NodePath, c.ConfigPath
	if *dir != "" {
		nodePath = filepath.Join(*dir, filepath.Base(nodePath))
		configPath = filepath.Join(*dir, filepath.Base(configPath))
	}
	keyPath := filepath.Join(filepath.Dir(nodePath), "node.key")
	certPath := filepath.Join(filepath.Dir(nodePath), "node.crt")
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return 0, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return 0, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return 0, err
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: new(big.Int).Add(serial, big.NewInt(1)),
		Subject:      pkix.Name{CommonName: *name},
		DNSNames:     []string{*name},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     now.AddDate(1, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, cert, cert, public, key)
	if err != nil {
		return 0, err
	}
	node := fmt.Sprintf(starterNode, *name, config.DefaultListenLocal)
	judges, detected := judgeBlocks()
	fleet := fmt.Sprintf(starterConfig, *name, peer.EncodePublicKey(public), judges)

	files := []initFile{
		{keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})},
		{certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})},
		{nodePath, []byte(node)},
		{configPath, []byte(fleet)},
	}
	if err := writeInitFiles(files); err != nil {
		return 0, err
	}
	if c.format == "json" {
		return 0, c.json(map[string]any{
			"status": "created", "files": []string{nodePath, configPath, keyPath, certPath},
			"detected_judges": append([]string{}, detected...), "next": "acdm service install",
		})
	}
	fmt.Fprintf(c.Out, "Created %s, %s, %s, and %s.\n", nodePath, configPath, keyPath, certPath)
	printNextSteps(c.Out, configPath, detected)
	return 0, nil
}

// judgeBlocks renders the commented judge options: a short description list,
// then one [[judge.chain]] block per starter judge. Uncommenting a block means
// removing the leading "# " from its three lines. It returns the names of the
// judge CLIs found on PATH.
func judgeBlocks() (string, []string) {
	var b strings.Builder
	var detected []string
	b.WriteString("# Judge CLIs, in order of preference. Uncomment ONE block (or several, for fallback).\n")
	for _, judge := range starterJudges {
		fmt.Fprintf(&b, "# %s: %s\n", judge.name, judge.note)
	}
	for _, judge := range starterJudges {
		status := "# not found on PATH"
		if path, err := lookPath(judge.argv[0]); err == nil {
			if abs, err := filepath.Abs(path); err == nil {
				path = abs
			}
			status = "# detected: " + path
			detected = append(detected, judge.name)
		}
		quoted := make([]string, len(judge.argv))
		for i, arg := range judge.argv {
			quoted[i] = fmt.Sprintf("%q", arg)
		}
		fmt.Fprintf(&b, "\n# [[judge.chain]]   %s\n# argv = [%s]\n# timeout = %q\n",
			status, strings.Join(quoted, ", "), judge.timeout)
	}
	return strings.TrimRight(b.String(), "\n"), detected
}

// printNextSteps is the human and agent walkthrough printed after init. Its
// wording is part of the setup contract; keep it in step with docs/onboarding.md.
func printNextSteps(w io.Writer, configPath string, detected []string) {
	fmt.Fprintln(w, "\nNext steps:")
	if len(detected) == 0 {
		fmt.Fprintln(w, "1. no judge CLI found: install one of claude/codex/ollama or see docs/judges.md")
	} else {
		fmt.Fprintf(w, "1. Pick a judge: uncomment one [[judge.chain]] block in %s (detected: %s).\n",
			configPath, strings.Join(detected, ", "))
	}
	fmt.Fprintln(w, "2. Run acdm as a service so asks never hit exit 5: acdm service install (or acdm serve in a terminal).")
	fmt.Fprintln(w, "3. Check the setup: acdm doctor")
	fmt.Fprintln(w, "4. Wire your agents: acdm mcp config --client <claude-code|codex|amp|cursor|opencode|gemini|json>")
	fmt.Fprintln(w, "5. Stay in shadow for a few days and review acdm report, then: acdm mode default live")
	fmt.Fprintln(w, "Full guide: https://github.com/Git-on-my-level/agent-condom/blob/main/docs/onboarding.md")
}

type initFile struct {
	path string
	data []byte
}

func writeInitFiles(files []initFile) (err error) {
	created := make([]string, 0, len(files))
	defer func() {
		if err != nil {
			for _, path := range created {
				err = errors.Join(err, os.Remove(path))
			}
		}
	}()
	for _, file := range files {
		if err := os.MkdirAll(filepath.Dir(file.path), 0700); err != nil {
			return err
		}
		out, err := os.OpenFile(file.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		created = append(created, file.path)
		_, writeErr := out.Write(file.data)
		if err := errors.Join(writeErr, out.Close()); err != nil {
			return err
		}
	}
	return nil
}

const starterNode = `name = %q
listen_local = %q

# Records every judged ask so "acdm replay --fail-on-leak" can test a policy or
# judge change against real history. Turn it on from day one, or replay has
# nothing to compare.
# corpus_dir = "~/.local/state/acdm/corpus"
`

// starterConfig is config.toml. The judge blocks come from judgeBlocks.
const starterConfig = `# acdm fleet config. Setup guide: docs/onboarding.md. Judge wiring: docs/judges.md.
version = 1

# This node. The public key pins its identity for peers.
[[node]]
name = %[1]q
public_key = %[2]q

# Judge: a read-only LLM that answers routine asks. Each [[judge.chain]] is tried
# in order and the next runs if one fails. If all fail, judge.final applies.
# "escalate" sends the ask to your human, the safe default. Test a judge with:
# acdm eval --file ask.json
[judge]
final = "escalate"

%[3]s

# Human surface: escalations are written as files that "acdm inbox" lists.
# Your front-door agent shows them to the human and runs "acdm resolve".
# max_open caps open escalations; the 6th non-p0 one is deferred.
[channel.inbox]
driver = "inbox"
home = "*"
max_open = 5

# Node alerts (not asks) use this chain.
[alerts]
chain = ["inbox"]

# Asks use project "default" unless they name another one. Mode "shadow" judges
# and records, but never delivers or answers the asker. Go live when the shadow
# outcomes look right: acdm mode default live
[project.default]
extends = "builtin:minimal"
mode = "shadow"

# Routes are tried in order. This one sends asks to the inbox.
[[project.default.route]]
chain = ["inbox"]
`
