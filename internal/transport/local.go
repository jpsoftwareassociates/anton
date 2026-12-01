package transport

import (
	"context"
	"os"
	"sort"
	"strings"
)

type localTransport struct{}

// NewLocal constructs a Transport that executes commands directly on the local host.
func NewLocal() Transport {
	return &localTransport{}
}

func (l *localTransport) Type() string {
	return TypeLocal
}

func (l *localTransport) Probe(ctx context.Context) error {
	return probeWithTransport(ctx, l)
}

func (l *localTransport) Exec(ctx context.Context, cmd Command) (Result, error) {
	if err := validateCommand(TypeLocal, cmd); err != nil {
		return Result{ExitCode: -1}, err
	}
	env := mergeEnv(os.Environ(), cmd.Env)
	return runSubprocess(ctx, TypeLocal, "exec", cmd.Program, cmd.Args, env, cmd.WorkDir)
}

func mergeEnv(base []string, overrides map[string]string) []string {
	if len(overrides) == 0 {
		return nil
	}
	envMap := make(map[string]string, len(base)+len(overrides))
	for _, entry := range base {
		if k, v, ok := strings.Cut(entry, "="); ok {
			envMap[k] = v
		}
	}
	for k, v := range overrides {
		envMap[k] = v
	}
	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+envMap[k])
	}
	return out
}
