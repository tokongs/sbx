package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/dockerenv"
)

const buildUsage = "usage: build [-f Dockerfile] <name> <context> [-- docker build flags]"

// build builds a Dockerfile with the user's Docker and has sbxd turn the result into a rootfs named name.
func build(ctx context.Context, c *api.Client, args []string) error {
	flags := flag.NewFlagSet("build", flag.ContinueOnError)
	file := flags.String("f", "", "Dockerfile to build (default: <context>/Dockerfile)")
	flags.Usage = func() { fmt.Fprintln(os.Stderr, buildUsage) }

	if err := flags.Parse(args); err != nil {
		return err
	}

	rest := flags.Args()

	var dockerFlags []string
	if i := slices.Index(rest, "--"); i >= 0 {
		rest, dockerFlags = rest[:i], rest[i+1:]
	}

	if len(rest) != 2 {
		return errors.New(buildUsage)
	}

	img, err := dockerenv.Build(ctx, c, dockerenv.Options{
		Name:        rest[0],
		ContextDir:  rest[1],
		Dockerfile:  *file,
		DockerFlags: dockerFlags,
		Output:      os.Stderr,
	})
	if err != nil {
		return err
	}

	fmt.Println(img.ID)

	return nil
}
