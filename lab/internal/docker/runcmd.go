// This file renders a ContainerSpec as the equivalent `docker run` command
// line, which the lab shows and stores with each run so a reader can repeat
// a deployment by hand.

package docker

import (
	"sort"
	"strings"
)

// RunCommand returns the `docker run -d` command line that creates the same
// container as Create(ctx, name, s): name, labels (sorted; Labels("") when s
// has none), CPU set, network, user, environment, entrypoint, volume mounts,
// image and command. Arguments are POSIX-shell-quoted only when needed.
func RunCommand(name string, s ContainerSpec) string {
	args := []string{"docker", "run", "-d", "--name", name}
	labels := s.Labels
	if len(labels) == 0 {
		labels = Labels("")
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--label", k+"="+labels[k])
	}
	if s.CpusetCpus != "" {
		args = append(args, "--cpuset-cpus", s.CpusetCpus)
	}
	if s.Network != "" {
		args = append(args, "--network", s.Network)
	}
	if s.User != "" {
		args = append(args, "--user", s.User)
	}
	for _, e := range s.Env {
		args = append(args, "-e", e)
	}
	cmd := s.Cmd
	if len(s.Entrypoint) > 0 {
		// docker run takes one --entrypoint word; the rest of the
		// entrypoint goes ahead of the command.
		args = append(args, "--entrypoint", s.Entrypoint[0])
		cmd = append(append([]string(nil), s.Entrypoint[1:]...), s.Cmd...)
	}
	for _, m := range s.Mounts {
		v := m.Volume + ":" + m.Target
		if m.ReadOnly {
			v += ":ro"
		}
		args = append(args, "-v", v)
	}
	args = append(args, s.Image)
	args = append(args, cmd...)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}

// shellQuote returns s unchanged when a POSIX shell would read it as one
// word as is, else s in single quotes; an empty s becomes a pair of single
// quotes.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-.,:/=@%+", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
