package project

import (
	"fmt"
	"strings"
)

// DefaultEnvironments is the environment list `coon init` writes when none is
// supplied: a single development environment using .dev.vars.
func DefaultEnvironments() []Environment {
	return []Environment{{Name: DefaultEnvironmentName, FileType: FileTypeDevVars}}
}

// ParseEnvironments parses the `--envs`/prompt syntax
// "dev=.dev.vars,prod=.env". Blank input yields DefaultEnvironments. Each entry
// is validated with the same rules as a .coon file.
func ParseEnvironments(list string) ([]Environment, error) {
	if strings.TrimSpace(list) == "" {
		return DefaultEnvironments(), nil
	}
	var envs []Environment
	for _, part := range strings.Split(list, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, fileType, ok := strings.Cut(part, "=")
		if !ok {
			return nil, fmt.Errorf("invalid environment %q: want name=fileType (e.g. dev=.dev.vars)", part)
		}
		envs = append(envs, Environment{
			Name:     strings.TrimSpace(name),
			FileType: strings.TrimSpace(fileType),
		})
	}
	// path "" keeps the messages plain: this input came from a flag, not a file.
	if err := validateEnvironments("", envs, func(int) int { return 0 }); err != nil {
		return nil, err
	}
	return envs, nil
}
