package config

import (
	"errors"
	"fmt"
)

// Sentinel errors. Command handlers map these to exit codes and user messages
// (plans/07-cli-overview.md) without matching on strings.
var (
	// ErrConfigInvalid reports a config.json that exists but could not be
	// parsed. The file is never repaired or reset.
	ErrConfigInvalid = errors.New("config invalid")
	// ErrServerNotFound reports a server name absent from the registry.
	ErrServerNotFound = errors.New("server not found")
	// ErrNoServer is returned by ResolveServerName when nothing selects a
	// server; its text is the spec-locked user message.
	ErrNoServer = errors.New("no server specified; run `coon server add` or `coon server use`")
)

// ServerNotFoundError names the missing server while matching
// ErrServerNotFound via errors.Is.
type ServerNotFoundError struct {
	// Name is the server that was looked up.
	Name string
}

// Error names the missing server.
func (e *ServerNotFoundError) Error() string {
	return fmt.Sprintf("server %q not found in the registry", e.Name)
}

// Is matches ErrServerNotFound.
func (e *ServerNotFoundError) Is(target error) bool { return target == ErrServerNotFound }

// Find returns the named server. A nil registry has no servers.
func Find(r *Registry, name string) (Server, bool) {
	if r == nil {
		return Server{}, false
	}
	for _, s := range r.Servers {
		if s.Name == name {
			return s, true
		}
	}
	return Server{}, false
}

// List returns the registry's servers in registration order. The result is a
// copy; mutating it does not touch the registry.
func List(r *Registry) []Server {
	if r == nil {
		return nil
	}
	out := make([]Server, len(r.Servers))
	copy(out, r.Servers)
	return out
}

// Add validates and appends a server. The URL is stored in canonical form with
// any trailing slash removed. Adding a name twice is an error — never a silent
// overwrite.
func Add(r *Registry, name, url string) error {
	if r == nil {
		return errors.New("add server: nil registry")
	}
	if err := ValidateName(name); err != nil {
		return err
	}
	normalized, err := ValidateURL(url)
	if err != nil {
		return err
	}
	if _, ok := Find(r, name); ok {
		return fmt.Errorf("server %q already exists; remove it first with `coon server remove %s`", name, name)
	}
	r.Servers = append(r.Servers, Server{Name: name, URL: normalized})
	if r.Version == 0 {
		r.Version = registryVersion
	}
	return nil
}

// Remove deletes a server. When the removed server was the default, the
// default is cleared so `defaultServer` never dangles.
func Remove(r *Registry, name string) error {
	if r == nil {
		return &ServerNotFoundError{Name: name}
	}
	for i, s := range r.Servers {
		if s.Name != name {
			continue
		}
		r.Servers = append(r.Servers[:i], r.Servers[i+1:]...)
		if r.DefaultServer == name {
			r.DefaultServer = ""
		}
		return nil
	}
	return &ServerNotFoundError{Name: name}
}

// Use sets name as the default server. The name must already be registered.
func Use(r *Registry, name string) error {
	if _, ok := Find(r, name); !ok {
		return &ServerNotFoundError{Name: name}
	}
	r.DefaultServer = name
	return nil
}

// ResolveServerName applies the spec-locked resolution order from
// plans/08-cli-config.md:
//
//  1. explicit --server flag
//  2. the nearest .coon's server
//  3. defaultServer
//  4. the only server in the registry
//
// It returns ErrNoServer when none of those apply and *ServerNotFoundError when
// the winning candidate is not in the registry. This is the single resolution
// function for every command.
func ResolveServerName(r *Registry, flag, projectServer string) (string, error) {
	candidates := []string{flag, projectServer}
	if r != nil {
		candidates = append(candidates, r.DefaultServer)
	}
	for _, name := range candidates {
		if name == "" {
			continue
		}
		if _, ok := Find(r, name); !ok {
			return "", &ServerNotFoundError{Name: name}
		}
		return name, nil
	}
	if r != nil && len(r.Servers) == 1 {
		return r.Servers[0].Name, nil
	}
	return "", ErrNoServer
}
