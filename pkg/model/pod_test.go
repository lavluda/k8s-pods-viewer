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

package model_test

import (
	"testing"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/lavluda/k8s-pods-viewer/pkg/model"
)

func testPod(namespace, name string) *v1.Pod {
	restartAlways := v1.ContainerRestartPolicyAlways
	p := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      name,
		},
		Status: v1.PodStatus{
			Phase: v1.PodPending,
		},
		Spec: v1.PodSpec{
			InitContainers: []v1.Container{
				{
					Image: "normalinit",
					Name:  "container",
					Resources: v1.ResourceRequirements{
						Requests: v1.ResourceList{
							v1.ResourceCPU:    resource.MustParse("1"),
							v1.ResourceMemory: resource.MustParse("1Gi"),
						},
					},
				},
				{
					Image: "sidecar",
					Name:  "container",
					Resources: v1.ResourceRequirements{
						Requests: v1.ResourceList{
							v1.ResourceCPU:    resource.MustParse("1"),
							v1.ResourceMemory: resource.MustParse("1Gi"),
						},
					},
					RestartPolicy: &restartAlways,
				},
			},
			Containers: []v1.Container{
				{
					Image: "test-image",
					Name:  "container",
					Resources: v1.ResourceRequirements{
						Requests: v1.ResourceList{
							v1.ResourceCPU:    resource.MustParse("1"),
							v1.ResourceMemory: resource.MustParse("1Gi"),
						},
					},
				},
			},
		},
	}
	return p
}
func TestNewPod(t *testing.T) {
	pod := testPod("default", "mypod")
	pod.Spec.NodeName = "mynode"
	p := model.NewPod(pod)
	if exp, got := "default", p.Namespace(); exp != got {
		t.Errorf("expected Namespace = %s, got %s", exp, got)
	}
	if exp, got := "mypod", p.Name(); exp != got {
		t.Errorf("expected Name = %s, got %s", exp, got)
	}
	if exp, got := "mynode", p.NodeName(); exp != got {
		t.Errorf("expected NodeName = %s, got %s", exp, got)
	}
	if exp, got := true, p.IsScheduled(); exp != got {
		t.Errorf("expected IsScheduled = %v, got %v", exp, got)
	}
	if exp, got := v1.PodPending, p.Phase(); exp != got {
		t.Errorf("expected Phase = %v, got %v", exp, got)
	}

	if exp, got := resource.MustParse("2"), p.Requested()[v1.ResourceCPU]; exp.Cmp(got) != 0 {
		t.Errorf("expected CPU = %s, got %s", exp.String(), got.String())
	}
	if exp, got := resource.MustParse("2Gi"), p.Requested()[v1.ResourceMemory]; exp.Cmp(got) != 0 {
		t.Errorf("expected Memory = %s, got %s", exp.String(), got.String())
	}
}

func TestPodUpdate(t *testing.T) {
	p := model.NewPod(testPod("default", "mypod"))
	if exp, got := "", p.NodeName(); got != exp {
		t.Errorf("expected NodeName == %s, got %s", exp, got)
	}
	replacement := testPod("default", "mypod")
	replacement.Spec.NodeName = "scheduled.node"
	p.Update(replacement)
	if exp, got := "scheduled.node", p.NodeName(); got != exp {
		t.Errorf("expected NodeName == %s, got %s", exp, got)
	}
}

func TestPodWorkloadUsesDeploymentForReplicaSetOwner(t *testing.T) {
	pod := testPod("default", "mypod")
	controller := true
	pod.Labels = map[string]string{"pod-template-hash": "7f9c4d7bb8"}
	pod.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: "apps/v1",
		Kind:       "ReplicaSet",
		Name:       "reporting-worker-7f9c4d7bb8",
		Controller: &controller,
	}}

	kind, name := model.NewPod(pod).Workload()
	if got, want := kind, "Deployment"; got != want {
		t.Fatalf("kind = %q, want %q", got, want)
	}
	if got, want := name, "reporting-worker"; got != want {
		t.Fatalf("name = %q, want %q", got, want)
	}
}

func TestPodHealthDetectsCrashLoop(t *testing.T) {
	pod := testPod("default", "mypod")
	pod.Status.Phase = v1.PodRunning
	pod.Status.ContainerStatuses = []v1.ContainerStatus{{
		Name: "container",
		State: v1.ContainerState{
			Waiting: &v1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
		},
	}}

	health := model.NewPod(pod).Health()
	if got, want := health.Label, "CrashLoop"; got != want {
		t.Fatalf("label = %q, want %q", got, want)
	}
	if got, want := health.Severity, model.PodHealthCritical; got != want {
		t.Fatalf("severity = %v, want %v", got, want)
	}
}

func TestPodRestartsSumsInitAndAppContainers(t *testing.T) {
	pod := testPod("default", "mypod")
	pod.Status.InitContainerStatuses = []v1.ContainerStatus{{RestartCount: 2}}
	pod.Status.ContainerStatuses = []v1.ContainerStatus{{RestartCount: 3}, {RestartCount: 1}}

	if got, want := model.NewPod(pod).Restarts(), 6; got != want {
		t.Fatalf("Restarts() = %d, want %d", got, want)
	}
}

func TestPodHealthRunningReadyIgnoresHistoricalRestartReason(t *testing.T) {
	pod := testPod("default", "mypod")
	pod.Status.Phase = v1.PodRunning
	pod.Status.Conditions = []v1.PodCondition{{
		Type:   v1.PodReady,
		Status: v1.ConditionTrue,
	}}
	pod.Status.ContainerStatuses = []v1.ContainerStatus{{
		Name:         "container",
		Ready:        true,
		RestartCount: 6,
		State: v1.ContainerState{
			Running: &v1.ContainerStateRunning{},
		},
		LastTerminationState: v1.ContainerState{
			Terminated: &v1.ContainerStateTerminated{
				Reason:   "Unknown",
				ExitCode: 255,
			},
		},
	}}

	health := model.NewPod(pod).Health()
	if got, want := health.Label, "Running"; got != want {
		t.Fatalf("label = %q, want %q", got, want)
	}
	if got, want := health.Severity, model.PodHealthHealthy; got != want {
		t.Fatalf("severity = %v, want %v", got, want)
	}
}

func TestPodHealthRunningNotReadyWarns(t *testing.T) {
	pod := testPod("default", "mypod")
	pod.Status.Phase = v1.PodRunning
	pod.Status.Conditions = []v1.PodCondition{{
		Type:   v1.PodReady,
		Status: v1.ConditionFalse,
	}}
	pod.Status.ContainerStatuses = []v1.ContainerStatus{{
		Name: "container",
		State: v1.ContainerState{
			Running: &v1.ContainerStateRunning{},
		},
	}}

	health := model.NewPod(pod).Health()
	if got, want := health.Label, "NotReady"; got != want {
		t.Fatalf("label = %q, want %q", got, want)
	}
	if got, want := health.Severity, model.PodHealthWarning; got != want {
		t.Fatalf("severity = %v, want %v", got, want)
	}
}

func TestPodHealthIgnoresCompletedInitContainer(t *testing.T) {
	pod := testPod("default", "mypod")
	pod.Status.Phase = v1.PodRunning
	pod.Status.Conditions = []v1.PodCondition{{Type: v1.PodReady, Status: v1.ConditionTrue}}
	pod.Status.InitContainerStatuses = []v1.ContainerStatus{{
		Name:  "init",
		State: v1.ContainerState{Terminated: &v1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}},
	}}
	pod.Status.ContainerStatuses = []v1.ContainerStatus{{
		Name:  "app",
		Ready: true,
		State: v1.ContainerState{Running: &v1.ContainerStateRunning{}},
	}}

	health := model.NewPod(pod).Health()
	if got, want := health.Severity, model.PodHealthHealthy; got != want {
		t.Fatalf("severity = %v (%s), want %v", got, health.Label, want)
	}

	// A failed init container is still a problem.
	pod.Status.Phase = v1.PodPending
	pod.Status.InitContainerStatuses[0].State.Terminated.ExitCode = 1
	pod.Status.InitContainerStatuses[0].State.Terminated.Reason = "Error"
	if got := model.NewPod(pod).Health().Severity; got != model.PodHealthCritical {
		t.Fatalf("failed init container severity = %v, want critical", got)
	}
}

func TestPodWorkloadKeepsStandaloneReplicaSet(t *testing.T) {
	pod := testPod("default", "mypod")
	pod.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "api-backend"}}

	if kind, name := model.NewPod(pod).Workload(); kind != "ReplicaSet" || name != "api-backend" {
		t.Fatalf("Workload() = %s %s, want ReplicaSet api-backend", kind, name)
	}
}

func TestNodeUsedCountsWhatTheSchedulerReserves(t *testing.T) {
	pod := testPod("default", "mypod")
	pod.Spec.NodeName = "mynode"
	pod.Spec.InitContainers[0].Resources.Requests[v1.ResourceCPU] = resource.MustParse("5")
	pod.Spec.Overhead = v1.ResourceList{v1.ResourceCPU: resource.MustParse("250m")}

	node := model.NewNode(testNode("mynode"))
	node.BindPod(model.NewPod(pod))
	if got := node.Used()[v1.ResourceCPU]; got.Cmp(resource.MustParse("5250m")) != 0 {
		t.Fatalf("Used() = %s, want 5250m", got.String())
	}
	if got := model.NewPod(pod).Requested()[v1.ResourceCPU]; got.Cmp(resource.MustParse("2")) != 0 {
		t.Fatalf("Requested() = %s, want 2 for the running containers", got.String())
	}
}

func TestPodLevelResourcesReplaceContainerSums(t *testing.T) {
	pod := testPod("default", "mypod")
	pod.Spec.Resources = &v1.ResourceRequirements{
		Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("3")},
		Limits:   v1.ResourceList{v1.ResourceCPU: resource.MustParse("4")},
	}
	p := model.NewPod(pod)
	if got := p.Requested()[v1.ResourceCPU]; got.Cmp(resource.MustParse("3")) != 0 {
		t.Fatalf("Requested() = %s, want 3", got.String())
	}
	if got := p.Limits()[v1.ResourceCPU]; got.Cmp(resource.MustParse("4")) != 0 {
		t.Fatalf("Limits() = %s, want 4", got.String())
	}
}

func TestPodLimitsNeedEveryContainerLimited(t *testing.T) {
	pod := testPod("default", "mypod")
	pod.Spec.InitContainers[1].Resources.Limits = v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m")}
	if got, ok := model.NewPod(pod).Limits()[v1.ResourceCPU]; ok {
		t.Fatalf("Limits() = %s, want none while a container is unlimited", got.String())
	}

	pod.Spec.Containers[0].Resources.Limits = v1.ResourceList{v1.ResourceCPU: resource.MustParse("2")}
	if got := model.NewPod(pod).Limits()[v1.ResourceCPU]; got.Cmp(resource.MustParse("2100m")) != 0 {
		t.Fatalf("Limits() = %s, want 2100m", got.String())
	}
}

func TestNodeUsedAddsEarlierSidecarsToAnInitStep(t *testing.T) {
	pod := testPod("default", "mypod")
	init := &pod.Spec.InitContainers
	*init = []v1.Container{(*init)[1], (*init)[0]} // the sidecar (1 CPU) starts first
	(*init)[1].Resources.Requests[v1.ResourceCPU] = resource.MustParse("5")

	node := model.NewNode(testNode("mynode"))
	node.BindPod(model.NewPod(pod))
	if got := node.Used()[v1.ResourceCPU]; got.Cmp(resource.MustParse("6")) != 0 {
		t.Fatalf("Used() = %s, want 6", got.String())
	}
}

func TestNodeUsedDuringInPlaceResize(t *testing.T) {
	cpu := func(value string) v1.ResourceList {
		return v1.ResourceList{v1.ResourceCPU: resource.MustParse(value)}
	}
	for _, tc := range []struct {
		name, spec, allocated, actuated, reason, want string
		podLevel                                      bool
	}{
		{name: "shrinking, not actuated yet", spec: "1", allocated: "1", actuated: "3", want: "3"},
		{name: "shrinking, not allocated yet", spec: "1", allocated: "3", actuated: "3", want: "3"},
		{name: "growing, deferred", spec: "4", allocated: "2", actuated: "2", reason: v1.PodReasonDeferred, want: "4"},
		{name: "growing, infeasible", spec: "9", allocated: "2", actuated: "2", reason: v1.PodReasonInfeasible, want: "2"},
		{name: "pod level shrinking", spec: "1", allocated: "1", actuated: "3", podLevel: true, want: "3"},
		{name: "pod level infeasible", spec: "9", allocated: "2", actuated: "2", reason: v1.PodReasonInfeasible, podLevel: true, want: "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := testPod("default", "mypod")
			pod.Spec.InitContainers = nil
			actuated := &v1.ResourceRequirements{Requests: cpu(tc.actuated)}
			if tc.podLevel {
				pod.Spec.Resources = &v1.ResourceRequirements{Requests: cpu(tc.spec)}
				pod.Status.AllocatedResources, pod.Status.Resources = cpu(tc.allocated), actuated
			} else {
				pod.Spec.Containers[0].Resources.Requests = cpu(tc.spec)
				pod.Status.ContainerStatuses = []v1.ContainerStatus{{Name: "container", AllocatedResources: cpu(tc.allocated), Resources: actuated}}
			}
			if tc.reason != "" {
				pod.Status.Conditions = []v1.PodCondition{{Type: v1.PodResizePending, Reason: tc.reason}}
			}
			node := model.NewNode(testNode("mynode"))
			node.BindPod(model.NewPod(pod))
			if got := node.Used()[v1.ResourceCPU]; got.Cmp(resource.MustParse(tc.want)) != 0 {
				t.Fatalf("Used() = %s, want %s", got.String(), tc.want)
			}
		})
	}
}
