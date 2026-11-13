
# Log Claude Code in with a long-lived token from `claude setup-token`, if sbx copied one in as a dotfile (see
# ~/.config/sbx/config.toml on the host). Appended to /etc/zsh/zshenv and /etc/bash.bashrc by the Dockerfile.
# Whatever runs in the sandbox can read the token; revoke it on claude.ai if the sandbox is compromised.
if [ -z "${CLAUDE_CODE_OAUTH_TOKEN:-}" ] && [ -r "$HOME/.config/claude-token" ]; then
  CLAUDE_CODE_OAUTH_TOKEN=$(cat "$HOME/.config/claude-token")
  export CLAUDE_CODE_OAUTH_TOKEN
fi
