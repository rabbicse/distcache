// Tests for RunCommand, the `docker run` rendering of a ContainerSpec.
package docker_test

import (
	"testing"

	"github.com/rabbicse/distcache/lab/internal/docker"
)

func TestRunCommand(t *testing.T) {
	s := docker.ContainerSpec{
		Image:      "redis:8.4",
		User:       "redis",
		CpusetCpus: "0-3",
		Network:    "n",
		Cmd:        []string{"redis-server", "--save", ""},
		Labels:     docker.Labels("r1"),
		Mounts:     []docker.Mount{{Volume: "distcache-lab-bin-abc", Target: "/opt/distcache", ReadOnly: true}},
	}
	want := "docker run -d --name t --label distcache-lab=1 --label distcache-lab.run=r1 --cpuset-cpus 0-3 --network n --user redis -v distcache-lab-bin-abc:/opt/distcache:ro redis:8.4 redis-server --save ''"
	if got := docker.RunCommand("t", s); got != want {
		t.Fatalf("RunCommand =\n%s\nwant\n%s", got, want)
	}
}

func TestRunCommand_QuotingAndDefaults(t *testing.T) {
	s := docker.ContainerSpec{
		Image:      "redis:8.4",
		Entrypoint: []string{"/opt/distcache/distcache-lab", "load"},
		Cmd:        []string{"--name", "it's here", "a b"},
		Env:        []string{"K=v w"},
	}
	want := `docker run -d --name t --label distcache-lab=1 -e 'K=v w' --entrypoint /opt/distcache/distcache-lab redis:8.4 load --name 'it'\''s here' 'a b'`
	if got := docker.RunCommand("t", s); got != want {
		t.Fatalf("RunCommand =\n%s\nwant\n%s", got, want)
	}
}
