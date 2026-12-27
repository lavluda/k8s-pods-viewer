/*
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/lavluda/k8s-pods-viewer/pkg/model"
)

func TestPinContextKeepsTheClusterOnScreen(t *testing.T) {
	write := func(current string) string {
		path := filepath.Join(t.TempDir(), "config")
		if err := os.WriteFile(path, []byte("apiVersion: v1\nkind: Config\ncurrent-context: "+current+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, tc := range []struct{ name, kubeconfig, flag, want, shown string }{
		{"current context", write("staging"), "", "staging", "staging"},
		{"flag", write("staging"), "prod", "prod", "prod"},
		{"context named current", write("current"), "", "current", "current"},
		{"no context", filepath.Join(t.TempDir(), "missing"), "", "", "current"},
	} {
		flags := Flags{Kubeconfig: tc.kubeconfig, Context: tc.flag}
		if shown := pinContext(&flags); shown != tc.shown || flags.Context != tc.want {
			t.Errorf("%s: shown %q, pinned %q, want %q and %q", tc.name, shown, flags.Context, tc.shown, tc.want)
		}
	}
}

func TestNewModelRunsKubectlInThePinnedContext(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "config")
	if err := os.WriteFile(kubeconfig, []byte("apiVersion: v1\nkind: Config\ncurrent-context: staging\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "log")
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\necho \"$@\" >> '"+log+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	flags := Flags{Kubeconfig: kubeconfig, PodSort: "creation=dsc", Style: "#04B575,#FFFF00,#FF0000"}
	runtime, err := prepareRuntimeConfig(flags)
	if err != nil {
		t.Fatal(err)
	}
	m := newModel(&flags, runtime)
	if flags.Context != "staging" {
		t.Fatalf("context for the API clients = %q, want staging", flags.Context)
	}
	m.Cluster().AddPod(model.NewPod(&v1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "api"}}))
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	_, describe := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("3")})
	if describe == nil {
		t.Fatal("no command for the describe action")
	}
	describe()
	got, err := os.ReadFile(log)
	if err != nil || !strings.HasPrefix(string(got), "--context staging describe pod") {
		t.Fatalf("kubectl arguments = %q (%v), want the pinned context", got, err)
	}
}

func TestPrepareRuntimeConfigSuccess(t *testing.T) {
	runtime, err := prepareRuntimeConfig(Flags{
		NodeSelector: "topology.kubernetes.io/zone=az1",
		PodSelector:  "app=api",
		Namespace:    "all",
		Resources:    "cpu, memory ,ephemeral-storage",
		Style:        "#04B575,#FFFF00,#FF0000",
	})
	if err != nil {
		t.Fatalf("prepareRuntimeConfig() error = %v", err)
	}

	if got, want := runtime.nodeSelector.String(), "topology.kubernetes.io/zone=az1"; got != want {
		t.Fatalf("nodeSelector = %q, want %q", got, want)
	}
	if got, want := runtime.podSelector.String(), "app=api"; got != want {
		t.Fatalf("podSelector = %q, want %q", got, want)
	}
	if got, want := len(runtime.resources), 3; got != want {
		t.Fatalf("len(resources) = %d, want %d", got, want)
	}
	if runtime.style == nil {
		t.Fatalf("style = nil, want non-nil")
	}
	if got, want := runtime.namespace, ""; got != want {
		t.Fatalf("namespace = %q, want %q", got, want)
	}
}

func TestPrepareRuntimeConfigInvalidStyle(t *testing.T) {
	_, err := prepareRuntimeConfig(Flags{
		Style: "#04B575,#FFFF00",
	})
	if err == nil {
		t.Fatalf("prepareRuntimeConfig() error = nil, want non-nil")
	}
}

func TestPrepareRuntimeConfigInvalidNodeSelector(t *testing.T) {
	_, err := prepareRuntimeConfig(Flags{
		Style:        "#04B575,#FFFF00,#FF0000",
		NodeSelector: "bad selector",
	})
	if err == nil {
		t.Fatalf("prepareRuntimeConfig() error = nil, want non-nil")
	}
}

func TestPrepareRuntimeConfigInvalidPodSelector(t *testing.T) {
	_, err := prepareRuntimeConfig(Flags{
		Style:       "#04B575,#FFFF00,#FF0000",
		PodSelector: "bad selector",
	})
	if err == nil {
		t.Fatalf("prepareRuntimeConfig() error = nil, want non-nil")
	}
}

func TestPrepareRuntimeConfigRejectsInvalidAccent(t *testing.T) {
	_, err := prepareRuntimeConfig(Flags{
		Style:  "#04B575,#FFFF00,#FF0000",
		Accent: "not-a-color",
	})
	if err == nil {
		t.Fatalf("prepareRuntimeConfig() with bad accent error = nil, want non-nil")
	}
}

func TestPrepareRuntimeConfigRejectsInvalidDensity(t *testing.T) {
	_, err := prepareRuntimeConfig(Flags{
		Style:   "#04B575,#FFFF00,#FF0000",
		Density: "spacious",
	})
	if err == nil {
		t.Fatalf("prepareRuntimeConfig() with bad density error = nil, want non-nil")
	}
}

func TestPrepareRuntimeConfigRejectsInvalidBarStyle(t *testing.T) {
	_, err := prepareRuntimeConfig(Flags{
		Style:    "#04B575,#FFFF00,#FF0000",
		BarStyle: "neon",
	})
	if err == nil {
		t.Fatalf("prepareRuntimeConfig() with bad bar-style error = nil, want non-nil")
	}
}

func TestConfigureAWSProfile(t *testing.T) {
	t.Setenv("AWS_PROFILE", "original")

	if err := configureAWSProfile(" alex "); err != nil {
		t.Fatalf("configureAWSProfile() error = %v", err)
	}
	if got, want := os.Getenv("AWS_PROFILE"), "alex"; got != want {
		t.Fatalf("AWS_PROFILE = %q, want %q", got, want)
	}
}

func TestConfigureAWSProfileEmptyKeepsExistingValue(t *testing.T) {
	t.Setenv("AWS_PROFILE", "existing")

	if err := configureAWSProfile("  "); err != nil {
		t.Fatalf("configureAWSProfile() error = %v", err)
	}
	if got, want := os.Getenv("AWS_PROFILE"), "existing"; got != want {
		t.Fatalf("AWS_PROFILE = %q, want %q", got, want)
	}
}
