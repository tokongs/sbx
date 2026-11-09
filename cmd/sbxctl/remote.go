package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tokongs/sbx/internal/api"
)

// remoteHelperName is the name Git runs a remote helper for sbx:// URLs by. Installing sbxctl under this name as
// well makes "git fetch" and "git push" work with sandboxes.
const remoteHelperName = "git-remote-sbx"

// parseRemoteURL splits "sbx://<sandbox>/<path>", or "<sandbox>/<path>" as Git passes "sbx::" addresses, into the
// sandbox and the absolute path of the repository in it.
func parseRemoteURL(url string) (sandbox, path string, err error) {
	rest := strings.TrimPrefix(url, "sbx://")

	sandbox, path, ok := strings.Cut(rest, "/")
	if !ok || sandbox == "" || path == "" {
		return "", "", fmt.Errorf("invalid sbx remote %q: want sbx://<sandbox>/<path>", url)
	}

	return sandbox, "/" + path, nil
}

// remoteHelper speaks Git's remote helper protocol with the "connect" capability: Git asks for git-upload-pack or
// git-receive-pack, and the helper connects it to that program running on the repository in the sandbox. See
// gitremote-helpers(7).
func remoteHelper(ctx context.Context, c *api.Client, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: git-remote-sbx <remote> <url> (run by git for sbx:// URLs)")
	}

	sandbox, repoPath, err := parseRemoteURL(args[1])
	if err != nil {
		return err
	}

	in := bufio.NewReader(os.Stdin)

	for {
		line, err := in.ReadString('\n')
		if errors.Is(err, io.EOF) && line == "" {
			return nil
		}

		if err != nil {
			return err
		}

		cmd := strings.TrimSpace(line)

		switch {
		case cmd == "":
			return nil
		case cmd == "capabilities":
			fmt.Fprint(os.Stdout, "connect\n\n")
		case strings.HasPrefix(cmd, "connect "):
			service := strings.TrimPrefix(cmd, "connect ")
			if service != "git-upload-pack" && service != "git-receive-pack" {
				return fmt.Errorf("unsupported service %q", service)
			}

			return connectService(ctx, c, sandbox, repoPath, service, in)
		default:
			return fmt.Errorf("unsupported remote helper command %q", cmd)
		}
	}
}

// connectService runs service on the repository in the sandbox and relays Git's stdin and stdout to it. Its exit
// status becomes the helper's.
func connectService(ctx context.Context, c *api.Client, sandbox, repoPath, service string, in io.Reader) error {
	req := api.ExecRequest{Args: []string{service, repoPath}}

	// Git asks for protocol versions through this variable, which upload-pack reads.
	if proto := os.Getenv("GIT_PROTOCOL"); proto != "" {
		req.Env = append(req.Env, "GIT_PROTOCOL="+proto)
	}

	conn, err := c.Exec(ctx, sandbox, req)
	if err != nil {
		return err
	}
	defer conn.Close()

	// An empty line tells Git the connection is established; from here stdin and stdout belong to the service.
	if _, err := fmt.Fprint(os.Stdout, "\n"); err != nil {
		return err
	}

	go func() {
		io.Copy(api.FrameWriter{W: conn, Type: api.FrameStdin}, in)
		api.WriteFrame(conn, api.FrameStdin, nil)
	}()

	for {
		typ, payload, err := api.ReadFrame(conn)
		if err != nil {
			return fmt.Errorf("%s in sandbox %s: %w", service, sandbox, err)
		}

		switch typ {
		case api.FrameStdout:
			if _, err := os.Stdout.Write(payload); err != nil {
				return err
			}
		case api.FrameStderr:
			os.Stderr.Write(payload)
		case api.FrameExit:
			code, err := api.ParseExit(payload)
			if err != nil {
				return err
			}

			if code != 0 {
				os.Exit(code)
			}

			return nil
		}
	}
}
