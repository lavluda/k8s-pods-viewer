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

package model

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestKubectlPassesKubeconfigListThroughEnv(t *testing.T) {
	u := NewPodsUIModel("cpu=dsc", nil)
	u.SetKubectlConfig("/home/me/.kube/a:/home/me/.kube/b", "demo")

	args := u.kubectlArgs("logs", "mypod")
	if want := []string{"--context", "demo", "logs", "mypod"}; !slices.Equal(args, want) {
		t.Fatalf("kubectlArgs() = %v, want %v", args, want)
	}
	if slices.Contains(args, "--kubeconfig") {
		t.Fatal("kubectlArgs() must not pass --kubeconfig: it rejects path lists")
	}

	cmd := u.kubectl(args...)
	if !slices.Contains(cmd.Env, "KUBECONFIG=/home/me/.kube/a:/home/me/.kube/b") {
		t.Fatalf("kubectl() env missing KUBECONFIG list, got %v", cmd.Env)
	}
}

func TestKubectlStaysInClusterWithoutAContext(t *testing.T) {
	for _, kubeconfig := range []string{"", "/home/me/.kube/config"} {
		u := NewPodsUIModel("cpu=dsc", nil)
		u.SetKubectlConfig(kubeconfig, "")
		if cmd := u.kubectl("get", "pods"); !slices.Contains(cmd.Env, "KUBECONFIG="+os.DevNull) {
			t.Fatalf("kubeconfig %q: kubectl can pick up a kubeconfig the client did not use", kubeconfig)
		}
	}
}

func TestScaleNamesTheAPIGroup(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	script := "#!/bin/sh\necho \"$@\" >> '" + log + "'\ncase \"$*\" in *\" get \"*) printf 3;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	u := NewPodsUIModel("cpu=dsc", nil)
	u.SetKubectlConfig("/dev/null", "demo")

	msg := u.scaleWorkloadCmd(ownedPod("apps/v1", "StatefulSet", "web"), -1)().(podMutationMsg)
	if msg.err != nil {
		t.Fatal(msg.err)
	}
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if want := "scale statefulset.apps/web -n default --replicas=2"; !strings.Contains(string(got), want) {
		t.Fatalf("kubectl calls = %q, want %q", got, want)
	}
}

func ownedPod(apiVersion, kind, name string) *Pod {
	return NewPod(&v1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "default", Name: "web-0", Labels: map[string]string{"pod-template-hash": "abc"},
		OwnerReferences: []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: name, Controller: boolPtr(true)}},
	}})
}

func TestScalableWorkloadRefChecksTheAPIGroup(t *testing.T) {
	for _, tc := range []struct{ apiVersion, kind, name, want string }{
		{"apps/v1", "StatefulSet", "web", "statefulset.apps/web"},
		{"apps/v1", "ReplicaSet", "web-abc", "deployment.apps/web"},
		{"v1", "ReplicationController", "web", "replicationcontroller/web"},
		{"apps.kruise.io/v1beta1", "StatefulSet", "web", ""},
		{"example.com/v1", "ReplicaSet", "web-abc", ""},
		{"example.com/v1", "Deployment", "web", ""},
	} {
		if got := scalableWorkloadRef(ownedPod(tc.apiVersion, tc.kind, tc.name)); got != tc.want {
			t.Errorf("%s %s: ref = %q, want %q", tc.apiVersion, tc.kind, got, tc.want)
		}
	}
}
