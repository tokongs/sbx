package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tokongs/sbx/internal/api"
)

// completeFiles and completeDirs tell the completion scripts to complete file or directory names instead.
const (
	completeFiles = ":files"
	completeDirs  = ":dirs"
)

// completeTimeout keeps completion responsive when sbxd is slow or the catalog has to be fetched.
const completeTimeout = 2 * time.Second

// command is a top-level sbxctl command, as offered by shell completion.
type command struct {
	name, description string
}

var commands = []command{
	{"images", "list installed images"},
	{"catalog", "list Firecracker CI images"},
	{"install", "install a Firecracker CI image"},
	{"import", "upload a local image"},
	{"download", "have sbxd download an image"},
	{"build", "build a Dockerfile into a rootfs"},
	{"rm", "remove an image"},
	{"ps", "list sandboxes"},
	{"launch", "create and boot a sandbox"},
	{"start", "boot a stopped sandbox again"},
	{"stop", "shut a sandbox down, keeping its disk"},
	{"destroy", "delete a sandbox and its disk"},
	{"shell", "open a shell in a sandbox"},
	{"exec", "run a command in a sandbox"},
	{"dotfiles", "copy your dotfiles into a sandbox again"},
	{"logs", "print a sandbox's console log"},
	{"allow", "change a sandbox's network allowlist"},
	{"mcp", "run MCP servers for sandboxes"},
	{"completion", "print a shell completion script"},
}

// candidate is one completion suggestion. The description is shown next to it by shells that support that.
type candidate struct {
	value, description string
}

// printCompletions prints the candidates for the last of words, the arguments typed after "sbxctl" so far. Each
// candidate is printed as "value\tdescription". It never fails: completion just offers nothing when sbxd can't
// be reached.
func printCompletions(c *api.Client, words []string) {
	ctx, cancel := context.WithTimeout(context.Background(), completeTimeout)
	defer cancel()

	for _, cand := range completions(ctx, c, words) {
		fmt.Printf("%s\t%s\n", cand.value, cand.description)
	}
}

func completions(ctx context.Context, c *api.Client, words []string) []candidate {
	// The -socket flag selects the daemon to ask, as it does for every other command.
	if len(words) > 2 && (words[0] == "-socket" || words[0] == "--socket") {
		c = api.NewClient(words[1])
		words = words[2:]
	}

	if len(words) <= 1 {
		out := make([]candidate, 0, len(commands))
		for _, cmd := range commands {
			out = append(out, candidate{cmd.name, cmd.description})
		}

		return out
	}

	// pos is the 1-based position of the argument being completed.
	cmd, pos := words[0], len(words)-1

	if cmd == "build" {
		return buildCandidates(words[1:])
	}

	// Commands that take flags before their arguments.
	switch cmd {
	case "launch":
		valueFlags := []string{"-allow", "-name", "-cpus", "-memory", "-disk", "-repo", "-dir", "-mcp"}

		switch argPosition(words[1:], valueFlags...) {
		case -1:
			return []candidate{
				{"-name", "name the sandbox"},
				{"-repo", "copy a local Git repository into the sandbox"},
				{"-dir", "where the repository goes in the sandbox"},
				{"-cpus", "number of vCPUs"},
				{"-memory", "memory in MiB"},
				{"-disk", "root filesystem size in GiB"},
				{"-allow", "hosts the sandbox may reach, e.g. github.com,*.golang.org"},
				{"-no-network", "allow no network access"},
				{"-mcp", "MCP servers from your config the sandbox may use"},
			}
		case 0:
			if words[len(words)-2] == "-repo" {
				return []candidate{{completeDirs, ""}}
			}
		case 1:
			// The kernel is optional, so the first argument is usually the rootfs.
			return append(imageCandidates(ctx, c, api.ImageKindRootfs), imageCandidates(ctx, c, api.ImageKindKernel)...)
		case 2:
			return imageCandidates(ctx, c, api.ImageKindRootfs)
		}

		return nil
	case "exec":
		switch argPosition(words[1:], "-dir") {
		case -1:
			return []candidate{{"-dir", "working directory"}}
		case 1:
			return sandboxCandidates(ctx, c, onlyRunning)
		}

		return nil
	case "allow":
		switch argPosition(words[1:], "-sandbox") {
		case -1:
			return []candidate{
				{"-rm", "remove the entries instead of adding them"},
				{"-sandbox", "the sandbox, if not the one of the nearest " + configName},
			}
		case 0:
			return sandboxCandidates(ctx, c, allSandboxes)
		}

		return nil
	case "logs":
		switch argPosition(words[1:]) {
		case -1:
			return []candidate{{"-network", "show allowed and refused connections"}}
		case 1:
			return sandboxCandidates(ctx, c, allSandboxes)
		}

		return nil
	}

	switch {
	case cmd == "images" && pos == 1, cmd == "import" && pos == 1, cmd == "download" && pos == 1:
		return []candidate{
			{string(api.ImageKindKernel), "kernel images"},
			{string(api.ImageKindRootfs), "root filesystems"},
		}
	case cmd == "import" && pos == 3:
		return []candidate{{completeFiles, ""}}
	case cmd == "install" && pos == 1:
		return catalogCandidates(ctx, c)
	case cmd == "rm" && pos == 1:
		return imageCandidates(ctx, c, "")
	case cmd == "shell" && pos == 1, cmd == "dotfiles" && pos == 1, cmd == "stop":
		return sandboxCandidates(ctx, c, onlyRunning)
	case cmd == "start":
		return sandboxCandidates(ctx, c, onlyStopped)
	case cmd == "destroy":
		return sandboxCandidates(ctx, c, allSandboxes)
	case cmd == "completion" && pos == 1:
		return []candidate{{"zsh", ""}, {"bash", ""}}
	}

	return nil
}

// argPosition returns the 1-based position among a command's arguments of the last of args, the word being
// completed, skipping flags and the values of valueFlags. It returns -1 when that word is a flag and 0 when it is a
// flag's value.
func argPosition(args []string, valueFlags ...string) int {
	pos := 0

	for i := 0; i < len(args)-1; i++ {
		switch {
		case slices.Contains(valueFlags, args[i]):
			if i++; i == len(args)-1 {
				return 0
			}
		case strings.HasPrefix(args[i], "-"):
		default:
			pos++
		}
	}

	if strings.HasPrefix(args[len(args)-1], "-") {
		return -1
	}

	return pos + 1
}

// buildCandidates completes "build [-f Dockerfile] <name> <context>": a file after -f, and a directory for the context.
func buildCandidates(args []string) []candidate {
	if len(args) >= 2 && args[len(args)-2] == "-f" {
		return []candidate{{completeFiles, ""}}
	}

	positional := 0

	for i := 0; i < len(args)-1; i++ {
		switch {
		case args[i] == "--":
			return nil
		case args[i] == "-f":
			i++
		default:
			positional++
		}
	}

	if positional == 1 {
		return []candidate{{completeDirs, ""}}
	}

	return nil
}

func imageCandidates(ctx context.Context, c *api.Client, kind api.ImageKind) []candidate {
	images, err := c.ListImages(ctx, kind)
	if err != nil {
		return nil
	}

	out := make([]candidate, 0, len(images))
	for _, img := range images {
		out = append(out, candidate{img.Name, fmt.Sprintf("%s, %s", img.Kind, formatSize(img.Size))})
	}

	return out
}

// Which sandboxes sandboxCandidates offers.
const (
	allSandboxes = iota
	onlyRunning
	onlyStopped
)

// sandboxCandidates lists sandboxes in the given states, by name if they have one.
func sandboxCandidates(ctx context.Context, c *api.Client, which int) []candidate {
	sandboxes, err := c.ListSandboxes(ctx)
	if err != nil {
		return nil
	}

	var out []candidate

	for _, sb := range sandboxes {
		running := sb.State == api.SandboxRunning
		if which == onlyRunning && !running || which == onlyStopped && running {
			continue
		}

		desc := "stopped"
		if running {
			desc = fmt.Sprintf("running for %s", time.Since(sb.StartedAt).Round(time.Second))
		}

		if sb.Name != "" {
			desc = sb.ID + ", " + desc
		}

		out = append(out, candidate{sandboxRef(sb), desc})
	}

	return out
}

func catalogCandidates(ctx context.Context, c *api.Client) []candidate {
	cat, err := c.Catalog(ctx)
	if err != nil {
		return nil
	}

	var out []candidate

	for _, e := range cat.Entries {
		if e.Installed {
			continue
		}

		out = append(out, candidate{e.Name, fmt.Sprintf("%s, %s", e.Kind, formatSize(e.Size))})
	}

	return out
}

// completionScript returns the completion script for a shell. The scripts ask "sbxctl __complete" for candidates.
func completionScript(shell string) (string, error) {
	switch shell {
	case "zsh":
		return zshCompletion, nil
	case "bash":
		return bashCompletion, nil
	}

	return "", errors.New("usage: completion <zsh|bash>")
}

const zshCompletion = `#compdef sbxctl

# zsh completion for sbxctl. Generated by "sbxctl completion zsh".

_sbxctl() {
  local -a lines candidates
  local line value

  lines=("${(@f)$(sbxctl __complete "${(@)words[2,CURRENT]}" 2>/dev/null)}")

  if [[ ${lines[1]} == "` + completeFiles + `"* ]]; then
    _files
    return
  elif [[ ${lines[1]} == "` + completeDirs + `"* ]]; then
    _files -/
    return
  fi

  for line in $lines; do
    [[ -z $line ]] && continue
    value=${line%%$'\t'*}
    candidates+=("${value//:/\\:}:${line#*$'\t'}")
  done

  _describe -t values 'sbxctl' candidates
}

if [[ $funcstack[1] == _sbxctl ]]; then
  _sbxctl "$@"
else
  compdef _sbxctl sbxctl
fi
`

const bashCompletion = `# bash completion for sbxctl. Generated by "sbxctl completion bash".

_sbxctl() {
  local cur=${COMP_WORDS[COMP_CWORD]}
  local out

  out=$(sbxctl __complete "${COMP_WORDS[@]:1:COMP_CWORD}" 2>/dev/null)

  if [[ $out == "` + completeFiles + `"* ]]; then
    mapfile -t COMPREPLY < <(compgen -f -- "$cur")
    return
  elif [[ $out == "` + completeDirs + `"* ]]; then
    mapfile -t COMPREPLY < <(compgen -d -- "$cur")
    return
  fi

  mapfile -t COMPREPLY < <(compgen -W "$(cut -f1 <<<"$out")" -- "$cur")
}

complete -F _sbxctl sbxctl
`
