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
	"strconv"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestFormatResourceQuantity(t *testing.T) {
	tests := []struct {
		name     string
		resource v1.ResourceName
		quantity string
		want     string
	}{
		{name: "cpu cores", resource: v1.ResourceCPU, quantity: "2", want: "2"},
		{name: "cpu millicores", resource: v1.ResourceCPU, quantity: "500m", want: "500m"},
		{name: "cpu nanocores", resource: v1.ResourceCPU, quantity: "4302645n", want: "5m"},
		{name: "memory unchanged", resource: v1.ResourceMemory, quantity: "512Mi", want: "512Mi"},
		{name: "memory keeps kib below threshold", resource: v1.ResourceMemory, quantity: "9999Ki", want: "9999Ki"},
		{name: "memory promotes kib at threshold", resource: v1.ResourceMemory, quantity: "10000Ki", want: "10Mi"},
		{name: "memory promotes mib at threshold", resource: v1.ResourceMemory, quantity: "10000Mi", want: "10Gi"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := formatResourceQuantity(tc.resource, resource.MustParse(tc.quantity))
			if got != tc.want {
				t.Fatalf("formatResourceQuantity(%s, %s) = %q, want %q", tc.resource, tc.quantity, got, tc.want)
			}
		})
	}
}

func TestPodRowKeepsStatusAndNodeVisibleWithLongName(t *testing.T) {
	uiModel := newPodsUIModelForSelectionTest(t)
	pod := NewPod(&v1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: strings.Repeat("worker-", 10) + "abc"},
		Spec:       v1.PodSpec{NodeName: "node-a"},
		Status:     v1.PodStatus{Phase: v1.PodRunning},
	})

	const width = 43
	block := uiModel.renderPodBlock(pod, true, map[string]string{"node-a": "node-1"}, width)
	first, _, _ := strings.Cut(ansi.Strip(block), "\n")
	if ansi.StringWidth(first) > width || !strings.Contains(first, "…   Running  ·  node-1") {
		t.Fatalf("pod row did not preserve status and node within %d columns: %q", width, first)
	}
}

func TestPodsUIModelViewShowsTransientStatus(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("creation=dsc", style)
	uiModel.SetTransientStatus("Kubernetes watch interrupted; reconnecting automatically...", time.Minute)

	if got := uiModel.View(); !strings.Contains(got, "Kubernetes watch interrupted; reconnecting automatically...") {
		t.Fatalf("View() missing transient status, got %q", got)
	}
}

func TestPodsUIModelViewHidesExpiredTransientStatus(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("creation=dsc", style)
	uiModel.SetTransientStatus("stale status", time.Millisecond)
	time.Sleep(10 * time.Millisecond)

	if got := uiModel.View(); strings.Contains(got, "stale status") {
		t.Fatalf("View() unexpectedly contained expired status, got %q", got)
	}
}

func TestFormatPodUsageSummaryUsesLimitWhenPresent(t *testing.T) {
	summary, pct := formatPodUsageSummary(
		v1.ResourceCPU,
		resource.MustParse("250m"),
		resource.MustParse("500m"),
		v1.ResourceList{v1.ResourceCPU: resource.MustParse("1000m")},
	)

	if got, want := summary, "used 250m req/lim 500m/1"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
	if got, want := pct, 0.25; got != want {
		t.Fatalf("pct = %v, want %v", got, want)
	}
}

func TestFormatPodUsageSummaryFallsBackToRequest(t *testing.T) {
	summary, pct := formatPodUsageSummary(
		v1.ResourceCPU,
		resource.MustParse("250m"),
		resource.MustParse("500m"),
		v1.ResourceList{},
	)

	if got, want := summary, "used 250m req/lim 500m/500m"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
	if got, want := pct, 0.5; got != want {
		t.Fatalf("pct = %v, want %v", got, want)
	}
}

func TestFormatPodUsageSummaryKeepsBestEffortVisible(t *testing.T) {
	summary, pct := formatPodUsageSummary(
		v1.ResourceCPU,
		resource.MustParse("2619660n"),
		resource.Quantity{},
		v1.ResourceList{},
	)

	if got, want := summary, "used 3m req/lim 0/-"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
	if got, want := pct, 0.0; got != want {
		t.Fatalf("pct = %v, want %v", got, want)
	}
}

func TestPodsUIModelViewShowsNamespaceGroupingAndNodeAliases(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("cpu=dsc", style)
	uiModel.SetContextName("prod-cluster")
	uiModel.SetNamespace("all")
	uiModel.width = 120

	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "ip-172-24-5-93"},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{
				v1.ResourceCPU:    resource.MustParse("2"),
				v1.ResourceMemory: resource.MustParse("2Gi"),
			},
		},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)

	pod := NewPod(&v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "reporting",
			Name:      "worker-0",
		},
		Spec: v1.PodSpec{
			NodeName: "ip-172-24-5-93",
			Containers: []v1.Container{{
				Resources: v1.ResourceRequirements{
					Requests: v1.ResourceList{
						v1.ResourceCPU:    resource.MustParse("500m"),
						v1.ResourceMemory: resource.MustParse("512Mi"),
					},
					Limits: v1.ResourceList{
						v1.ResourceCPU:    resource.MustParse("1"),
						v1.ResourceMemory: resource.MustParse("1Gi"),
					},
				},
			}},
		},
		Status: v1.PodStatus{Phase: v1.PodRunning},
	})
	pod.SetUsage(v1.ResourceList{
		v1.ResourceCPU:    resource.MustParse("700m"),
		v1.ResourceMemory: resource.MustParse("768Mi"),
	})
	uiModel.Cluster().AddPod(pod)

	got := uiModel.View()
	if !strings.Contains(got, "Context: prod-cluster") {
		t.Fatalf("View() missing context bar, got %q", got)
	}
	if !strings.Contains(got, "reporting") {
		t.Fatalf("View() missing namespace group header, got %q", got)
	}
	if !strings.Contains(got, "worker-0") {
		t.Fatalf("View() missing pod name, got %q", got)
	}
	if !strings.Contains(got, "node-1") {
		t.Fatalf("View() missing compact node alias, got %q", got)
	}
}

func TestPodsUIModelViewAppliesFilterQuery(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("cpu=dsc", style)
	uiModel.filterQuery = "api"

	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a"},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{v1.ResourceCPU: resource.MustParse("2")},
		},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)

	newTestPod := func(name string) *Pod {
		pod := NewPod(&v1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      name,
			},
			Spec: v1.PodSpec{
				NodeName: "node-a",
				Containers: []v1.Container{{
					Resources: v1.ResourceRequirements{
						Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("250m")},
					},
				}},
			},
			Status: v1.PodStatus{Phase: v1.PodRunning},
		})
		pod.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m")})
		return pod
	}

	uiModel.Cluster().AddPod(newTestPod("api-0"))
	uiModel.Cluster().AddPod(newTestPod("worker-0"))

	got := uiModel.View()
	if !strings.Contains(got, "api-0") {
		t.Fatalf("View() missing filtered pod, got %q", got)
	}
	if strings.Contains(got, "worker-0") {
		t.Fatalf("View() unexpectedly contained filtered-out pod, got %q", got)
	}
	if !strings.Contains(got, "Shown: 1") {
		t.Fatalf("View() missing filtered count, got %q", got)
	}
}

func TestPodsUIModelViewHighlightsSelectedPod(t *testing.T) {
	uiModel := newPodsUIModelForSelectionTest(t)

	got := uiModel.View()
	if !strings.Contains(got, "▌") || !strings.Contains(got, "api-0") {
		t.Fatalf("View() missing selected pod marker, got %q", got)
	}
	if !uiModel.hasSelectedPod || uiModel.selectedPod.name != "api-0" {
		t.Fatalf("selection state = %+v, want api-0", uiModel.selectedPod)
	}
}

func TestPodsUIModelEnterOpensActionMenu(t *testing.T) {
	uiModel := newPodsUIModelForSelectionTest(t)

	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})

	got := uiModel.View()
	if !strings.Contains(got, "POD ACTIONS") {
		t.Fatalf("View() missing action menu, got %q", got)
	}
	if !strings.Contains(got, "Exec") || !strings.Contains(got, "Logs") || !strings.Contains(got, "Describe") {
		t.Fatalf("View() missing action labels, got %q", got)
	}
}

func TestPodsUIModelDownMovesSelection(t *testing.T) {
	uiModel := newPodsUIModelForSelectionTest(t)

	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})

	if !uiModel.hasSelectedPod || uiModel.selectedPod.name != "worker-0" {
		t.Fatalf("selection state after Down = %+v, want worker-0", uiModel.selectedPod)
	}
	got := uiModel.View()
	if !strings.Contains(got, "▌") || !strings.Contains(got, "worker-0") {
		t.Fatalf("View() missing moved selection marker, got %q", got)
	}
}

func TestPodsUIModelKeyboardPauseFreezesAutoSortOrder(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("cpu=dsc", style)
	uiModel.width = 120

	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a"},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{v1.ResourceCPU: resource.MustParse("2")},
		},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)

	addTestSelectionPod(uiModel, "default", "api-0")
	addTestSelectionPod(uiModel, "default", "worker-0")

	apiPod, ok := uiModel.Cluster().GetPod("default", "api-0")
	if !ok {
		t.Fatal("missing api pod")
	}
	workerPod, ok := uiModel.Cluster().GetPod("default", "worker-0")
	if !ok {
		t.Fatal("missing worker pod")
	}
	apiPod.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse("500m")})
	workerPod.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m")})

	state := uiModel.buildPodListState()
	if got, want := state.renderedPods[0].Name(), "api-0"; got != want {
		t.Fatalf("first pod before keyboard pause = %q, want %q", got, want)
	}

	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	apiPod.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse("50m")})
	workerPod.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse("900m")})

	state = uiModel.buildPodListState()
	if got, want := state.renderedPods[0].Name(), "api-0"; got != want {
		t.Fatalf("first pod during keyboard pause = %q, want %q", got, want)
	}
	if got, want := state.renderedPods[1].Name(), "worker-0"; got != want {
		t.Fatalf("second pod during keyboard pause = %q, want %q", got, want)
	}

	uiModel.autoSortPausedUntil = time.Now().Add(-time.Second)
	state = uiModel.buildPodListState()
	if got, want := state.renderedPods[0].Name(), "worker-0"; got != want {
		t.Fatalf("first pod after keyboard pause expires = %q, want %q", got, want)
	}
}

func TestPodsUIModelEnterUsesMovedSelection(t *testing.T) {
	uiModel := newPodsUIModelForSelectionTest(t)

	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})

	got := uiModel.View()
	if !strings.Contains(got, "default/worker-0") {
		t.Fatalf("View() missing selected pod identity in action menu, got %q", got)
	}
}

func TestPodsUIModelSelectionFollowsRenderedGroupedOrder(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 120

	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a"},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{v1.ResourceCPU: resource.MustParse("2")},
		},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)

	addPod := func(namespace, name string) {
		pod := NewPod(&v1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: namespace,
				Name:      name,
			},
			Spec: v1.PodSpec{
				NodeName: "node-a",
				Containers: []v1.Container{{
					Name: "app",
					Resources: v1.ResourceRequirements{
						Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("250m")},
					},
				}},
			},
			Status: v1.PodStatus{Phase: v1.PodRunning},
		})
		pod.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m")})
		uiModel.Cluster().AddPod(pod)
	}

	addPod("alpha", "api-0")
	addPod("beta", "api-1")
	addPod("alpha", "api-2")

	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})

	if !uiModel.hasSelectedPod || uiModel.selectedPod.namespace != "alpha" || uiModel.selectedPod.name != "api-2" {
		t.Fatalf("selection did not follow rendered grouped order, got %+v", uiModel.selectedPod)
	}
}

func TestPodsUIModelLogsActionPromptsForContainerWhenMultipleContainers(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("cpu=dsc", style)
	uiModel.width = 160
	pod := NewPod(&v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "api-0",
		},
		Spec: v1.PodSpec{
			Containers: []v1.Container{
				{Name: "app"},
				{Name: "sidecar"},
			},
		},
		Status: v1.PodStatus{Phase: v1.PodRunning},
	})
	uiModel.Cluster().AddPod(pod)

	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})

	got := uiModel.View()
	if !strings.Contains(got, "CONTAINER FOR LOGS") {
		t.Fatalf("View() missing container selection overlay, got %q", got)
	}
	if !strings.Contains(got, "app") || !strings.Contains(got, "sidecar") {
		t.Fatalf("View() missing container names, got %q", got)
	}
}

func TestPodsUIModelActionMenuShowsScalingForDeployments(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	// name=asc ensures api-0 ('a') sorts before filler-X ('f') so it is the
	// selected pod when Enter is pressed.
	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 160
	pod := NewPod(&v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "api-0",
			Labels:    map[string]string{"pod-template-hash": "7d9d6f7f4b"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       "api-7d9d6f7f4b",
				Controller: boolPtr(true),
			}},
		},
		Spec: v1.PodSpec{
			Containers: []v1.Container{{Name: "app"}},
		},
		Status: v1.PodStatus{Phase: v1.PodRunning},
	})
	uiModel.Cluster().AddPod(pod)
	// Filler inflates the background so the full popup is not clipped.
	addFillerBackgroundForPopupTest(t, uiModel)

	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})

	got := uiModel.View()
	if !strings.Contains(got, "Kill Pod") {
		t.Fatalf("View() missing kill action, got %q", got)
	}
	if !strings.Contains(got, "Scale -1") || !strings.Contains(got, "Scale +1") {
		t.Fatalf("View() missing scale actions, got %q", got)
	}
}

func TestDisplayedPodActionOptionsFollowRenderedOrder(t *testing.T) {
	pod := NewPod(&v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "api-0",
			Labels:    map[string]string{"pod-template-hash": "7d9d6f7f4b"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       "api-7d9d6f7f4b",
				Controller: boolPtr(true),
			}},
		},
		Status: v1.PodStatus{Phase: v1.PodRunning},
	})

	got := displayedPodActionOptions(pod)
	want := []podActionKind{
		podActionExec,
		podActionLogs,
		podActionDescribe,
		podActionScaleDown,
		podActionScaleUp,
		podActionKill,
	}

	if len(got) != len(want) {
		t.Fatalf("displayedPodActionOptions() length = %d, want %d", len(got), len(want))
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("displayedPodActionOptions()[%d] = %q, want %q", index, got[index], want[index])
		}
	}
}

func TestPodsUIModelKillActionRequiresConfirmation(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 160
	pod := NewPod(&v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "api-0",
		},
		Spec: v1.PodSpec{
			Containers: []v1.Container{{Name: "app"}},
		},
		Status: v1.PodStatus{Phase: v1.PodRunning},
	})
	uiModel.Cluster().AddPod(pod)
	addFillerBackgroundForPopupTest(t, uiModel)

	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})

	got := uiModel.View()
	if !strings.Contains(got, "CONFIRM ACTION") {
		t.Fatalf("View() missing confirmation state, got %q", got)
	}
	if !strings.Contains(got, "Delete this pod now?") {
		t.Fatalf("View() missing delete confirmation text, got %q", got)
	}
	if !strings.Contains(got, "enter Confirm") || !strings.Contains(got, "esc Cancel") {
		t.Fatalf("View() missing highlighted confirm buttons, got %q", got)
	}
}

func TestPodsUIModelConfirmButtonsSupportKeyboardNavigation(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("cpu=dsc", style)
	pod := NewPod(&v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "api-0",
		},
		Spec: v1.PodSpec{
			Containers: []v1.Container{{Name: "app"}},
		},
		Status: v1.PodStatus{Phase: v1.PodRunning},
	})
	uiModel.Cluster().AddPod(pod)

	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})

	uiModel.Update(tea.KeyMsg{Type: tea.KeyRight})
	if !uiModel.confirmActionOpen {
		t.Fatalf("confirm dialog should still be open after moving focus")
	}
	if uiModel.confirmActionIndex != 1 {
		t.Fatalf("confirmActionIndex = %d, want 1", uiModel.confirmActionIndex)
	}

	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if uiModel.confirmActionOpen {
		t.Fatalf("confirm dialog should close after selecting cancel")
	}
	if !uiModel.actionMenuOpen {
		t.Fatalf("action menu should reopen after selecting cancel")
	}
}

func TestPodsUIModelInitialLoadStaysOnFirstPage(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 160
	uiModel.height = 32

	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a"},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{v1.ResourceCPU: resource.MustParse("2")},
		},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)

	addTestSelectionPod(uiModel, "default", "z-last")
	uiModel.View()
	if !uiModel.hasSelectedPod || uiModel.selectedPod.name != "z-last" {
		t.Fatalf("initial selection missing, got %+v", uiModel.selectedPod)
	}

	for index := 0; index < 16; index++ {
		addTestSelectionPod(uiModel, "default", "a-pod-"+strconv.Itoa(index))
	}

	uiModel.View()
	if !uiModel.hasSelectedPod || uiModel.selectedPod.name != "a-pod-0" {
		t.Fatalf("View() did not re-anchor to the first rendered pod, got %+v", uiModel.selectedPod)
	}
	if uiModel.paginator.Page != 0 {
		t.Fatalf("View() did not stay on the first page, got page %d", uiModel.paginator.Page)
	}
}

func TestPodsUIModelWideLayoutUsesDynamicColumns(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 320
	uiModel.height = 24
	addSelectionTestNode(uiModel)
	for i := 0; i < 18; i++ {
		addTestSelectionPod(uiModel, "default", fmt.Sprintf("api-%02d", i))
	}

	state := uiModel.buildPodListState()
	if got := len(state.pages[0].columns); got < 3 {
		t.Fatalf("wide page column count = %d, want at least 3", got)
	}

	uiModel.width = 180
	state = uiModel.buildPodListState()
	if got := len(state.pages[0].columns); got != 1 {
		t.Fatalf("narrow page column count = %d, want 1", got)
	}

	uiModel.width = 260
	uiModel.showDetails = true
	state = uiModel.buildPodListState()
	if got := len(state.pages[0].columns); got < 2 {
		t.Fatalf("detailed wide page column count = %d, want at least 2", got)
	}
}

func TestPodsUIModelWideLayoutRepeatsGroupHeaderAcrossColumns(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 320
	uiModel.height = 18
	addSelectionTestNode(uiModel)
	for i := 0; i < 14; i++ {
		addTestSelectionPod(uiModel, "shared", fmt.Sprintf("api-%02d", i))
	}

	got := uiModel.View()
	if count := strings.Count(got, "▸ shared"); count < 2 {
		t.Fatalf("expected repeated group header in multi-column layout, got count %d\n%s", count, got)
	}
}

func TestPodsUIModelMultiColumnNavigation(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 320
	uiModel.height = 24
	addSelectionTestNode(uiModel)
	for i := 0; i < 18; i++ {
		addTestSelectionPod(uiModel, "default", fmt.Sprintf("api-%02d", i))
	}

	state := uiModel.buildPodListState()
	if len(state.pages[0].columns) < 3 {
		t.Fatalf("expected multi-column layout, got %d columns", len(state.pages[0].columns))
	}
	if first := state.pages[0].columns[0].pods[0].Name(); first != "api-00" {
		t.Fatalf("unexpected first pod %q", first)
	}

	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	if got := uiModel.selectedPod.name; got != state.pages[0].columns[0].pods[1].Name() {
		t.Fatalf("down selected %q, want %q", got, state.pages[0].columns[0].pods[1].Name())
	}

	uiModel.Update(tea.KeyMsg{Type: tea.KeyRight})
	nextState := uiModel.buildPodListState()
	want := nextState.pages[0].columns[1].pods[1].Name()
	if got := uiModel.selectedPod.name; got != want {
		t.Fatalf("right selected %q, want %q", got, want)
	}

	uiModel.Update(tea.KeyMsg{Type: tea.KeyLeft})
	if got := uiModel.selectedPod.name; got != nextState.pages[0].columns[0].pods[1].Name() {
		t.Fatalf("left selected %q, want %q", got, nextState.pages[0].columns[0].pods[1].Name())
	}
}

func TestPodsUIModelMultiColumnPagingKeys(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 320
	uiModel.height = 12
	addSelectionTestNode(uiModel)
	for i := 0; i < 24; i++ {
		addTestSelectionPod(uiModel, "default", fmt.Sprintf("api-%02d", i))
	}

	initial := uiModel.buildPodListState()
	if len(initial.pages) < 2 {
		t.Fatalf("expected multiple pages, got %d", len(initial.pages))
	}

	uiModel.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	state := uiModel.buildPodListState()
	if got := uiModel.paginator.Page; got != 1 {
		t.Fatalf("pgdown page = %d, want 1", got)
	}
	if got := uiModel.selectedPod.name; got != state.pages[1].columns[0].pods[0].Name() {
		t.Fatalf("pgdown selected %q, want first pod on page 2", got)
	}

	uiModel.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'['}})
	if got := uiModel.paginator.Page; got != 0 {
		t.Fatalf("[ page = %d, want 0", got)
	}
}

func TestPodsUIModelSingleColumnLeftRightStillPages(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 160
	uiModel.height = 12
	addSelectionTestNode(uiModel)
	for i := 0; i < 12; i++ {
		addTestSelectionPod(uiModel, "default", fmt.Sprintf("api-%02d", i))
	}

	state := uiModel.buildPodListState()
	if len(state.pages) < 2 {
		t.Fatalf("expected multiple pages, got %d", len(state.pages))
	}
	if got := len(state.pages[0].columns); got != 1 {
		t.Fatalf("expected single column layout, got %d columns", got)
	}

	uiModel.Update(tea.KeyMsg{Type: tea.KeyRight})
	if got := uiModel.paginator.Page; got != 1 {
		t.Fatalf("right page = %d, want 1", got)
	}
}

func newPodsUIModelForSelectionTest(t *testing.T) *PodsUIModel {
	t.Helper()

	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("name=asc", style)
	// Use a wide terminal so the right-column popup path is active.
	uiModel.width = 160

	addSelectionTestNode(uiModel)

	for _, name := range []string{"api-0", "worker-0"} {
		addTestSelectionPod(uiModel, "default", name)
	}

	return uiModel
}

func addSelectionTestNode(uiModel *PodsUIModel) {
	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a"},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{v1.ResourceCPU: resource.MustParse("2")},
		},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)
}

func addTestSelectionPod(uiModel *PodsUIModel, namespace string, name string) {
	pod := NewPod(&v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      name,
		},
		Spec: v1.PodSpec{
			NodeName: "node-a",
			Containers: []v1.Container{{
				Name: "app",
				Resources: v1.ResourceRequirements{
					Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("250m")},
				},
			}},
		},
		Status: v1.PodStatus{Phase: v1.PodRunning},
	})
	pod.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m")})
	uiModel.Cluster().AddPod(pod)
}

func boolPtr(v bool) *bool {
	return &v
}

// addFillerBackgroundForPopupTest adds a node and several simple filler pods so
// the sideBySideFixed combined body is tall enough that the 18-line floating
// action popup is not clipped by the overlayAt boundary guard.  Tests that
// assert on popup content (Kill Pod, Scale, Confirm buttons) must call this.
func addFillerBackgroundForPopupTest(t *testing.T, uiModel *PodsUIModel) {
	t.Helper()
	node := NewNode(&v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a"},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{v1.ResourceCPU: resource.MustParse("4")},
		},
	})
	node.Show()
	uiModel.Cluster().AddNode(node)

	for i := 0; i < 6; i++ {
		p := NewPod(&v1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "filler",
				Name:      fmt.Sprintf("filler-%d", i),
			},
			Spec: v1.PodSpec{
				NodeName:   "node-a",
				Containers: []v1.Container{{Name: "app"}},
			},
			Status: v1.PodStatus{Phase: v1.PodRunning},
		})
		uiModel.Cluster().AddPod(p)
	}
}

func TestFooterPagingChipIsNotDuplicated(t *testing.T) {
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}

	uiModel := NewPodsUIModel("name=asc", style)
	uiModel.width = 320
	uiModel.height = 24
	addSelectionTestNode(uiModel)
	for i := 0; i < 18; i++ {
		addTestSelectionPod(uiModel, "default", fmt.Sprintf("api-%02d", i))
	}
	if !uiModel.isMultiColumnState(uiModel.buildPodListState()) {
		t.Fatalf("test setup did not produce a multi-column layout")
	}

	var footer strings.Builder
	uiModel.writeFooter(&footer)
	got := ansi.Strip(footer.String())

	if n := strings.Count(got, "page"); n != 1 {
		t.Fatalf("footer has %d \"page\" labels, want 1: %q", n, got)
	}
	for _, key := range []string{"pgup/dn", "[/]"} {
		if !strings.Contains(got, key) {
			t.Fatalf("footer is missing paging key %q: %q", key, got)
		}
	}
}

func newSelectionTestModel(t *testing.T) *PodsUIModel {
	t.Helper()
	style, err := ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}
	uiModel := NewPodsUIModel("name=asc", style)
	addSelectionTestNode(uiModel)
	addTestSelectionPod(uiModel, "default", "api-0")
	addTestSelectionPod(uiModel, "default", "db-0")
	return uiModel
}

func TestPodsUIModelMenusCloseWhenTheirPodIsGone(t *testing.T) {
	for _, tc := range []struct {
		name string
		open func(*PodsUIModel)
	}{
		{"action menu", func(*PodsUIModel) {}},
		{"confirmation", func(u *PodsUIModel) { u.resolvePodAction(podActionKill) }},
		{"container picker", func(u *PodsUIModel) {
			u.actionMenuOpen, u.containerMenuOpen, u.pendingAction = false, true, podActionExec
		}},
	} {
		for _, redraw := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/redraw=%t", tc.name, redraw), func(t *testing.T) {
				uiModel := newSelectionTestModel(t)
				uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
				uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
				tc.open(uiModel)

				uiModel.Cluster().DeletePod("default", "db-0")
				if redraw {
					uiModel.View()
				}
				// A redraw shows the menu closed, so enter then opens a new one.
				_, cmd := uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
				if cmd != nil || uiModel.viewerOpen {
					t.Fatal("enter ran the action on a pod the user did not choose")
				}
				if uiModel.confirmActionOpen || uiModel.containerMenuOpen {
					t.Fatal("menu of the deleted pod is still open")
				}
			})
		}
	}
}

func TestPodsUIModelResizeDoesNotAddTickLoops(t *testing.T) {
	uiModel := newSelectionTestModel(t)
	if _, cmd := uiModel.Update(tea.WindowSizeMsg{Width: 100, Height: 30}); cmd != nil {
		t.Fatal("resize started another tick loop")
	}
}

func TestPodsUIModelIgnoresOutputOfAnotherViewer(t *testing.T) {
	uiModel := newSelectionTestModel(t)
	uiModel.openViewer("Describe: default/db-0")
	uiModel.Update(podActionOutputMsg{title: "Logs: default/api-0", body: "stale"})
	if !uiModel.viewerLoading || uiModel.viewerTitle != "Describe: default/db-0" {
		t.Fatalf("late output replaced the open viewer: title %q", uiModel.viewerTitle)
	}
}

func TestPodsUIModelViewDropsTerminalControls(t *testing.T) {
	const hostile = "\x1b]52;c;cHduZWQ=\x07\x1b[2J\x1b[>4;1m\u009b2J\x1bcok\x1b[31mred"
	assertSafe := func(t *testing.T, got, text string) {
		t.Helper()
		if !strings.Contains(got, text) {
			t.Fatalf("View() does not contain %q: %q", text, got)
		}
		for _, bad := range []string{"\x1b]", "\x1b[2J", "\x1b[>", "\x1bc", "\u009b", "\x07"} {
			if strings.Contains(got, bad) {
				t.Fatalf("View() contains %q: %q", bad, got)
			}
		}
	}

	t.Run("logs", func(t *testing.T) {
		uiModel := newSelectionTestModel(t)
		uiModel.openViewer("Logs: default/api-0")
		uiModel.Update(podActionOutputMsg{title: "Logs: default/api-0", body: hostile + "\tend"})
		got := uiModel.View()
		assertSafe(t, got, "ok\x1b[31mred")
		if !strings.Contains(got, "red    end"+ansi.ResetStyle) {
			t.Fatalf("View() must expand tabs and reset colors: %q", got)
		}
	})
	t.Run("owner reference", func(t *testing.T) {
		uiModel := newSelectionTestModel(t)
		uiModel.groupMode = groupModeWorkload
		uiModel.Cluster().AddPod(NewPod(&v1.Pod{ObjectMeta: metav1.ObjectMeta{
			Namespace: "default", Name: "api-1",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: hostile}},
		}}))
		assertSafe(t, uiModel.View(), "okred")
	})
}

func TestPodsUIModelViewSurvivesAnyTerminalSize(t *testing.T) {
	uiModel := newSelectionTestModel(t)
	uiModel.SetResources([]string{"cpu", "memory"})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	for _, menu := range []bool{false, true} {
		uiModel.actionMenuOpen = menu
		for width := 0; width <= 200; width += 25 {
			for height := 0; height <= 50; height += 10 {
				uiModel.Update(tea.WindowSizeMsg{Width: width, Height: height})
				uiModel.View()
			}
		}
	}
}

func TestFormatResourceQuantityKeepsCountsUnscaled(t *testing.T) {
	if got := formatResourceQuantity("nvidia.com/gpu", resource.MustParse("2")); got != "2" {
		t.Fatalf("formatResourceQuantity(gpu) = %q, want 2", got)
	}
	if got := formatResourceQuantity(v1.ResourceEphemeralStorage, resource.MustParse("2Gi")); got != "2048Mi" {
		t.Fatalf("formatResourceQuantity(ephemeral-storage) = %q, want 2048Mi", got)
	}
}

func TestZeroLimitMeansNoLimit(t *testing.T) {
	summary := summarizePodUsage(v1.ResourceCPU, resource.MustParse("50m"), resource.MustParse("100m"),
		v1.ResourceList{v1.ResourceCPU: resource.MustParse("0")})
	if summary.pct != 0.5 {
		t.Fatalf("pct = %v, want 0.5 of the request", summary.pct)
	}
}

func TestPodsUIModelMenusCloseWhenTheirPodIsReplaced(t *testing.T) {
	replace := func(u *PodsUIModel, uid types.UID) {
		u.Cluster().AddPod(NewPod(&v1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "db-0", UID: uid},
			Spec:       v1.PodSpec{NodeName: "node-a", Containers: []v1.Container{{Name: "app"}, {Name: "proxy"}}},
			Status:     v1.PodStatus{Phase: v1.PodRunning},
		}))
	}
	for _, action := range []podActionKind{podActionDescribe, podActionLogs, podActionExec, podActionKill} {
		t.Run(string(action), func(t *testing.T) {
			uiModel := newSelectionTestModel(t)
			replace(uiModel, "1")
			uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
			uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
			if action != podActionDescribe {
				uiModel.resolvePodAction(action)
			}

			replace(uiModel, "2")
			_, cmd := uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
			if cmd != nil || uiModel.actionMenuOpen || uiModel.confirmActionOpen || uiModel.containerMenuOpen {
				t.Fatal("the menu of db-0 carried over to its replacement")
			}
			if got := uiModel.currentStatus(); !strings.Contains(got, "replaced") {
				t.Fatalf("status = %q, want it to say the pod was replaced", got)
			}
		})
	}
}

func TestPodsUIModelMenusCloseWhenTheWorkloadChanges(t *testing.T) {
	uiModel := newSelectionTestModel(t)
	own := func(owner string) {
		uiModel.Cluster().AddPod(NewPod(&v1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "db-0", UID: "1", OwnerReferences: []metav1.OwnerReference{
				{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: owner, Controller: boolPtr(true)},
			}},
			Spec:   v1.PodSpec{NodeName: "node-a", Containers: []v1.Container{{Name: "app"}}},
			Status: v1.PodStatus{Phase: v1.PodRunning},
		}))
	}
	own("old")
	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	uiModel.resolvePodAction(podActionScaleDown)
	own("old")
	if uiModel.View(); !uiModel.confirmActionOpen {
		t.Fatal("an update of the same pod closed the confirmation")
	}

	own("new")
	if _, cmd := uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil || uiModel.confirmActionOpen {
		t.Fatal("the confirmation for old carried over to new")
	}
}

func TestResolvePodActionNeedsTheMenuOfTheSamePod(t *testing.T) {
	uiModel := newSelectionTestModel(t)
	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	// The pod goes away after the key handler looked it up.
	uiModel.Cluster().DeletePod("default", "db-0")
	if cmd := uiModel.resolvePodAction(podActionKill); cmd != nil || uiModel.confirmActionOpen {
		t.Fatal("the action moved on to the next pod")
	}
}

func TestPodsUIModelTellsFilteredPodsFromGoneOnes(t *testing.T) {
	uiModel := newSelectionTestModel(t)
	uiModel.Update(tea.KeyMsg{Type: tea.KeyDown})
	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	uiModel.filterQuery = "api"
	uiModel.View()
	if got := uiModel.currentStatus(); uiModel.actionMenuOpen || strings.Contains(got, "gone") || !strings.Contains(got, "filter") {
		t.Fatalf("status = %q, want it to blame the filter", got)
	}
}

func TestPodsUIModelTellsPodsOfAGoneNodeFromFilteredOnes(t *testing.T) {
	uiModel := newSelectionTestModel(t)
	uiModel.filterQuery = "db"
	uiModel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !uiModel.actionMenuOpen {
		t.Fatal("no menu to lose")
	}
	uiModel.Cluster().DeleteNode("node-a")
	uiModel.View()
	if got := uiModel.currentStatus(); !strings.Contains(got, "is gone") {
		t.Fatalf("status = %q, want it to say the pod is gone", got)
	}
}

func TestPodsUIModelStripsControlsBeforeFittingWidth(t *testing.T) {
	const width = 100
	hostile := "\x1b]52;c;" + strings.Repeat("A", 300) + "\x07\u202eevil\u2066"
	check := func(t *testing.T, uiModel *PodsUIModel) {
		t.Helper()
		uiModel.width = width
		got := uiModel.View()
		if strings.ContainsAny(got, "\u202e\u2066") {
			t.Error("View() contains bidi controls")
		}
		for _, line := range strings.Split(got, "\n") {
			if w := ansi.StringWidth(line); w > width {
				t.Errorf("line is %d cells wide, want at most %d", w, width)
			}
		}
	}
	t.Run("logs", func(t *testing.T) {
		uiModel := newSelectionTestModel(t)
		uiModel.openViewer("Logs: default/api-0")
		uiModel.Update(podActionOutputMsg{title: "Logs: default/api-0", body: hostile})
		check(t, uiModel)
	})
	t.Run("owner and status reason", func(t *testing.T) {
		uiModel := newSelectionTestModel(t)
		uiModel.groupMode = groupModeWorkload
		uiModel.Cluster().AddPod(NewPod(&v1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "api-1", OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: hostile}}},
			Status: v1.PodStatus{ContainerStatuses: []v1.ContainerStatus{{
				State: v1.ContainerState{Waiting: &v1.ContainerStateWaiting{Reason: "\x1b]0;title\x07Wait"}},
			}}},
		}))
		check(t, uiModel)
	})
}

func TestNodePanelMarksScheduledRequests(t *testing.T) {
	uiModel := newSelectionTestModel(t)
	uiModel.Cluster().AddPod(NewPod(&v1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "init"},
		Spec: v1.PodSpec{NodeName: "node-a", InitContainers: []v1.Container{{
			Resources: v1.ResourceRequirements{Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("2")}},
		}}},
	}))
	panel := ansi.Strip(uiModel.renderNodeUsagePanel(uiModel.Cluster().Stats().Nodes, uiModel.Cluster().VisiblePods(), nil, 60, ClusterCost{}))
	// The init container alone fills the 2 CPU node, so the marker is in the last cell.
	if !strings.Contains(panel, "-|  ") {
		t.Fatalf("request marker is not at 100%%:\n%s", panel)
	}
}
