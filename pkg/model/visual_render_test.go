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
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestPanelLayoutSnapshot is a lightweight smoke render that confirms the
// Direction-B paneled layout assembles cleanly at a realistic terminal size:
// top bar above the body, KPI strip not chopped, pods panel + side panels
// don't overlap, and the footer chips render.
func TestPanelLayoutSnapshot(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatal(err)
	}
	uiModel := NewPodsUIModel("cpu=dsc", style)
	uiModel.width = 180
	uiModel.height = 40
	uiModel.SetContextName("prod-cluster")
	uiModel.SetNamespace("staging")
	uiModel.SetResources([]string{string(v1.ResourceCPU), string(v1.ResourceMemory)})

	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "node-a",
			Labels: map[string]string{
				"node.kubernetes.io/instance-type": "t3.medium",
				"topology.kubernetes.io/zone":      "us-east-1a",
				"eks.amazonaws.com/nodegroup":      "workers",
				"eks.amazonaws.com/capacityType":   "SPOT",
			},
		},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{
				v1.ResourceCPU:    resource.MustParse("4"),
				v1.ResourceMemory: resource.MustParse("8Gi"),
			},
		},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)

	addPod := func(name string, cpu, mem string) {
		pod := NewPod(&v1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name},
			Spec: v1.PodSpec{
				NodeName: "node-a",
				Containers: []v1.Container{{
					Name: "app",
					Resources: v1.ResourceRequirements{
						Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("500m"), v1.ResourceMemory: resource.MustParse("256Mi")},
						Limits:   v1.ResourceList{v1.ResourceCPU: resource.MustParse("1"), v1.ResourceMemory: resource.MustParse("512Mi")},
					},
				}},
			},
			Status: v1.PodStatus{Phase: v1.PodRunning},
		})
		pod.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse(cpu), v1.ResourceMemory: resource.MustParse(mem)})
		uiModel.Cluster().AddPod(pod)
	}
	addPod("api-0", "750m", "320Mi")
	addPod("worker-0", "200m", "180Mi")

	out := uiModel.View()
	for _, want := range []string{
		"k8s-pods-viewer",
		"Context: prod-cluster",
		"Namespace: staging",
		"PODS",
		"UNHEALTHY",
		"CLUSTER CPU",
		"CLUSTER MEMORY",
		"Shown:",
		"warn",
		"PODS · GROUPED BY NAMESPACE",
		"NODE PRESSURE",
		"HIGHLIGHTS",
		"nav",
		"actions",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("View() missing %q\n%s", want, out)
		}
	}

	// No line should exceed the configured width (after stripping ANSI). Allow
	// a small fudge factor for the right-pane separator/spacing.
	for i, line := range strings.Split(out, "\n") {
		if w := ansi.StringWidth(line); w > uiModel.width+2 {
			t.Fatalf("line %d wider than terminal (%d > %d): %q", i, w, uiModel.width+2, line)
		}
	}

	if testing.Verbose() {
		fmt.Println(out)
	}
}

func TestNodeDetailsRenderOnlyInDetailedMode(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatal(err)
	}
	uiModel := NewPodsUIModel("cpu=dsc", style)
	uiModel.width = 180
	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "node-a",
			Labels: map[string]string{
				"node.kubernetes.io/instance-type": "t3.medium",
				"topology.kubernetes.io/zone":      "us-east-1a",
				"eks.amazonaws.com/nodegroup":      "workers",
			},
		},
		Status: v1.NodeStatus{Allocatable: v1.ResourceList{v1.ResourceCPU: resource.MustParse("2")}},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)

	// The node pressure rows stay compact; instance metadata lives in the
	// platform node panel instead, which renders in both modes.
	if got := uiModel.View(); strings.Contains(got, "pool workers") {
		t.Fatalf("compact View() unexpectedly contains node pressure details")
	}
	uiModel.showDetails = true
	got := uiModel.View()
	for _, want := range []string{"EKS", "t3.medium", "pool workers", "us-east-1a"} {
		if !strings.Contains(got, want) {
			t.Fatalf("detailed View() missing %q\n%s", want, got)
		}
	}
}

func TestWideLayoutRendersMultiplePodColumns(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatal(err)
	}
	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 320
	uiModel.height = 24
	uiModel.SetContextName("prod-cluster")
	uiModel.SetNamespace("default")

	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a"},
		Status:     v1.NodeStatus{Allocatable: v1.ResourceList{v1.ResourceCPU: resource.MustParse("4")}},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)

	for i := 0; i < 18; i++ {
		pod := NewPod(&v1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: fmt.Sprintf("api-%02d", i)},
			Spec: v1.PodSpec{
				NodeName: "node-a",
				Containers: []v1.Container{{
					Name:      "app",
					Resources: v1.ResourceRequirements{Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("250m")}},
				}},
			},
			Status: v1.PodStatus{Phase: v1.PodRunning},
		})
		pod.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m")})
		uiModel.Cluster().AddPod(pod)
	}

	out := uiModel.View()
	for _, want := range []string{"api-00", "api-06", "api-10"} {
		if !strings.Contains(out, want) {
			t.Fatalf("wide multi-column view missing %q\n%s", want, out)
		}
	}
	for i, line := range strings.Split(out, "\n") {
		if w := ansi.StringWidth(line); w > uiModel.width+2 {
			t.Fatalf("line %d wider than terminal (%d > %d): %q", i, w, uiModel.width+2, line)
		}
	}
}

// TestPopupOverlay verifies the action popup floats over the pod list without
// changing the total line count (sidebar stays fully visible alongside it).
func TestPopupOverlay(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatal(err)
	}
	uiModel := NewPodsUIModel("cpu=dsc", style)
	uiModel.width = 180
	uiModel.height = 40
	uiModel.SetContextName("prod-cluster")
	uiModel.SetNamespace("staging")
	uiModel.SetResources([]string{string(v1.ResourceCPU), string(v1.ResourceMemory)})

	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a"},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{
				v1.ResourceCPU:    resource.MustParse("4"),
				v1.ResourceMemory: resource.MustParse("8Gi"),
			},
		},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)
	addPod := func(name string, cpu, mem string) {
		pod := NewPod(&v1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name},
			Spec: v1.PodSpec{
				NodeName: "node-a",
				Containers: []v1.Container{{
					Name: "app",
					Resources: v1.ResourceRequirements{
						Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("500m"), v1.ResourceMemory: resource.MustParse("256Mi")},
						Limits:   v1.ResourceList{v1.ResourceCPU: resource.MustParse("1"), v1.ResourceMemory: resource.MustParse("512Mi")},
					},
				}},
			},
			Status: v1.PodStatus{Phase: v1.PodRunning},
		})
		pod.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse(cpu), v1.ResourceMemory: resource.MustParse(mem)})
		uiModel.Cluster().AddPod(pod)
	}
	// Add enough pods that the combined body is taller than the popup (~18 lines).
	addPod("api-0", "750m", "320Mi")
	addPod("worker-0", "200m", "180Mi")
	addPod("cache-0", "120m", "128Mi")
	addPod("queue-0", "60m", "96Mi")
	addPod("proxy-0", "30m", "64Mi")
	addPod("monitor-0", "10m", "32Mi")

	// Open the action menu on the first pod
	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})

	outWithPopup := uiModel.View()

	// Popup content must be present
	if !strings.Contains(outWithPopup, "POD ACTIONS") {
		t.Fatalf("popup missing POD ACTIONS title")
	}
	// Sidebar must still be present (not replaced)
	if !strings.Contains(outWithPopup, "NODE PRESSURE") {
		t.Fatalf("sidebar NODE PRESSURE missing when popup is open")
	}
	if !strings.Contains(outWithPopup, "HIGHLIGHTS") {
		t.Fatalf("sidebar HIGHLIGHTS missing when popup is open")
	}

	// Line count must not change compared to view without popup
	uiModel.actionMenuOpen = false
	outWithout := uiModel.View()
	uiModel.actionMenuOpen = true

	linesWithPopup := strings.Count(outWithPopup, "\n")
	linesWithout := strings.Count(outWithout, "\n")
	if linesWithPopup != linesWithout {
		t.Fatalf("popup changed line count: with=%d without=%d\nwith popup:\n%s", linesWithPopup, linesWithout, outWithPopup)
	}

	if testing.Verbose() {
		fmt.Println(outWithPopup)
	}
}

func TestPopupOverlayStaysInLeftPaneForMultiColumnLayout(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatal(err)
	}
	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 320
	uiModel.height = 20
	uiModel.SetContextName("prod-cluster")
	uiModel.SetNamespace("staging")

	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a"},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{
				v1.ResourceCPU:    resource.MustParse("4"),
				v1.ResourceMemory: resource.MustParse("8Gi"),
			},
		},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)

	for i := 0; i < 18; i++ {
		pod := NewPod(&v1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: fmt.Sprintf("api-%02d", i)},
			Spec: v1.PodSpec{
				NodeName: "node-a",
				Containers: []v1.Container{{
					Name: "app",
					Resources: v1.ResourceRequirements{
						Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("250m"), v1.ResourceMemory: resource.MustParse("256Mi")},
					},
				}},
			},
			Status: v1.PodStatus{Phase: v1.PodRunning},
		})
		pod.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m"), v1.ResourceMemory: resource.MustParse("64Mi")})
		uiModel.Cluster().AddPod(pod)
	}

	uiModel.Update(tea.KeyMsg{Type: tea.KeyRight})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})

	outWithPopup := uiModel.View()
	if !strings.Contains(outWithPopup, "POD ACTIONS") {
		t.Fatalf("popup missing POD ACTIONS title")
	}
	if !strings.Contains(outWithPopup, "NODE PRESSURE") || !strings.Contains(outWithPopup, "HIGHLIGHTS") {
		t.Fatalf("sidebar missing while popup is open\n%s", outWithPopup)
	}

	if !strings.Contains(outWithPopup, "esc close") {
		t.Fatalf("popup clipped in multi-column mode\n%s", outWithPopup)
	}
	if lines := strings.Count(outWithPopup, "\n") + 1; lines > uiModel.height {
		t.Fatalf("popup made the view %d lines, taller than the %d-line terminal", lines, uiModel.height)
	}
}

// TestPopupOverlayIsNotClipped verifies every action stays visible when the pod
// list is shorter than the popup or the selected pod is near the bottom.
func TestPopupOverlayIsNotClipped(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		pods     int
		moveDown int
		height   int
	}{
		{name: "short list", pods: 1, height: 40},
		{name: "last pod of a full list", pods: 7, moveDown: 6, height: 40},
		{name: "short list in a small terminal", pods: 1, height: 28},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uiModel := NewPodsUIModel("name=asc", style)
			uiModel.width = 180
			uiModel.height = tc.height
			uiModel.SetResources([]string{string(v1.ResourceCPU), string(v1.ResourceMemory)})
			controller := true
			for i := 0; i < tc.pods; i++ {
				uiModel.Cluster().AddPod(NewPod(&v1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
						Name:      fmt.Sprintf("api-%d", i),
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion: "apps/v1", Kind: "StatefulSet", Name: "api", Controller: &controller,
						}},
					},
					Spec:   v1.PodSpec{Containers: []v1.Container{{Name: "app"}}},
					Status: v1.PodStatus{Phase: v1.PodRunning},
				}))
			}
			for i := 0; i < tc.moveDown; i++ {
				uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
			}
			uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})

			out := ansi.Strip(uiModel.View())
			for _, want := range []string{"POD ACTIONS", "Describe", "Scale +1", "Kill Pod", "esc close"} {
				if !strings.Contains(out, want) {
					t.Errorf("popup is missing %q\n%s", want, out)
				}
			}
			if lines := strings.Count(out, "\n") + 1; lines > tc.height {
				t.Errorf("view is %d lines, taller than the %d-line terminal", lines, tc.height)
			}
		})
	}
}
