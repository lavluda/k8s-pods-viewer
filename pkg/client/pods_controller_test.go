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

package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"

	"github.com/lavluda/k8s-pods-viewer/pkg/model"
)

func TestSeedNodesForbiddenEnablesPodOnlyMode(t *testing.T) {
	kubeClient := fake.NewSimpleClientset()
	kubeClient.PrependReactor("list", "nodes", forbiddenReactor("nodes"))
	uiModel := newTestUIModel(t)
	controller := NewPodsController(kubeClient, nil, uiModel, labels.Everything(), labels.Everything(), "production")

	if controller.seedNodes(context.Background(), uiModel.Cluster()) {
		t.Fatal("seedNodes() = true, want false for forbidden node access")
	}
	if uiModel.Cluster().NodeDataAvailable() {
		t.Fatal("NodeDataAvailable() = true, want false")
	}
	if got := uiModel.View(); !strings.Contains(got, "pod-only mode") {
		t.Fatalf("View() missing pod-only mode status, got %q", got)
	}
}

func TestSeedPodsForbiddenStopsPodWatchStartup(t *testing.T) {
	kubeClient := fake.NewSimpleClientset()
	kubeClient.PrependReactor("list", "pods", forbiddenReactor("pods"))
	uiModel := newTestUIModel(t)
	controller := NewPodsController(kubeClient, nil, uiModel, labels.Everything(), labels.Everything(), "production")

	if controller.seedPods(context.Background(), uiModel.Cluster()) {
		t.Fatal("seedPods() = true, want false for forbidden pod access")
	}
	if got := uiModel.View(); !strings.Contains(got, `Pod access forbidden for namespace "production"`) {
		t.Fatalf("View() missing namespace-scoped RBAC guidance, got %q", got)
	}
}

func TestCanWatchPodsForbiddenReturnsFalse(t *testing.T) {
	kubeClient := fake.NewSimpleClientset()
	kubeClient.PrependWatchReactor("pods", func(action ktesting.Action) (bool, watch.Interface, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", nil)
	})
	uiModel := newTestUIModel(t)
	controller := NewPodsController(kubeClient, nil, uiModel, labels.Everything(), labels.Everything(), "production")

	if controller.canWatchPods(context.Background()) {
		t.Fatal("canWatchPods() = true, want false for forbidden pod watch")
	}
	if got := uiModel.View(); !strings.Contains(got, "Pod watch forbidden") {
		t.Fatalf("View() missing pod watch RBAC guidance, got %q", got)
	}
}

func forbiddenReactor(resource string) ktesting.ReactionFunc {
	return func(action ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: resource}, "", nil)
	}
}

func newTestUIModel(t *testing.T) *model.PodsUIModel {
	t.Helper()
	style, err := model.ParseStyle("#04B575,#FFFF00,#FF0000")
	if err != nil {
		t.Fatalf("ParseStyle() error = %v", err)
	}
	return model.NewPodsUIModel("name=asc", style)
}

// newListServer serves the given lists and keeps watches open without events.
func newListServer(t *testing.T, lists map[string]runtime.Object) kubernetes.Interface {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		query := r.URL.Query()
		switch {
		case query.Get("sendInitialEvents") != "":
			// Like a server without streaming lists: the client falls back to list.
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonInvalid, Code: http.StatusUnprocessableEntity})
		case query.Get("watch") != "":
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			_ = json.NewEncoder(w).Encode(lists[r.URL.Path])
		}
	}))
	t.Cleanup(server.Close)
	kubeClient, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: runtime.ContentTypeJSON}})
	if err != nil {
		t.Fatalf("NewForConfig() error = %v", err)
	}
	return kubeClient
}

func TestWatchesDropObjectsGoneSinceTheInitialFetch(t *testing.T) {
	newPod := func(name string, phase v1.PodPhase) v1.Pod {
		return v1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name}, Status: v1.PodStatus{Phase: phase}}
	}
	listMeta := metav1.ListMeta{ResourceVersion: "1"}
	kubeClient := newListServer(t, map[string]runtime.Object{
		"/api/v1/pods": &v1.PodList{
			TypeMeta: metav1.TypeMeta{Kind: "PodList", APIVersion: "v1"}, ListMeta: listMeta,
			Items: []v1.Pod{newPod("kept", v1.PodRunning), newPod("finished", v1.PodSucceeded)},
		},
		"/api/v1/nodes": &v1.NodeList{
			TypeMeta: metav1.TypeMeta{Kind: "NodeList", APIVersion: "v1"}, ListMeta: listMeta,
			Items: []v1.Node{{ObjectMeta: metav1.ObjectMeta{Name: "kept"}}},
		},
	})
	uiModel := newTestUIModel(t)
	cluster := uiModel.Cluster()
	for _, name := range []string{"kept", "finished", "deleted"} {
		pod := newPod(name, v1.PodRunning)
		cluster.AddPod(model.NewPod(&pod))
	}
	for _, name := range []string{"kept", "deleted"} {
		cluster.AddNode(model.NewNode(&v1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}))
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	controller := NewPodsController(kubeClient, nil, uiModel, labels.Everything(), labels.Everything(), "")
	controller.startNodeWatch(ctx, cluster)
	controller.startPodWatch(ctx, cluster)

	names := func() string {
		var got []string
		for _, name := range []string{"kept", "finished", "deleted"} {
			if _, ok := cluster.GetPod("default", name); ok {
				got = append(got, "pod/"+name)
			}
			if _, ok := cluster.GetNodeByName(name); ok {
				got = append(got, "node/"+name)
			}
		}
		return strings.Join(got, " ")
	}
	const want = "pod/kept node/kept"
	for deadline := time.Now().Add(5 * time.Second); names() != want; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("known objects = %q, want %q", names(), want)
		}
	}
}

func TestRefreshPodMetricsNeverShowsEmptyUsage(t *testing.T) {
	uiModel := newTestUIModel(t)
	cluster := uiModel.Cluster()
	for _, name := range []string{"api", "idle"} {
		cluster.AddPod(model.NewPod(&v1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name}}))
	}
	api, _ := cluster.GetPod("default", "api")
	idle, _ := cluster.GetPod("default", "idle")
	idle.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse("1")})

	metricsClient := metricsfake.NewSimpleClientset()
	metricsClient.PrependReactor("list", "pods", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, &metricsv1beta1.PodMetricsList{Items: []metricsv1beta1.PodMetrics{{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "api"},
			Containers: []metricsv1beta1.ContainerMetrics{
				{Usage: v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m")}},
				{Usage: v1.ResourceList{v1.ResourceCPU: resource.MustParse("50m")}},
			},
		}}}, nil
	})
	controller := NewPodsController(fake.NewSimpleClientset(), metricsClient, uiModel, labels.Everything(), labels.Everything(), "")
	refresh := func() {
		if err := controller.refreshPodMetrics(context.Background(), cluster); err != nil {
			t.Errorf("refreshPodMetrics() error = %v", err)
		}
	}
	refresh()
	if got := api.Usage()[v1.ResourceCPU]; got.Cmp(resource.MustParse("150m")) != 0 {
		t.Fatalf("usage = %s, want 150m", got.String())
	}
	if got := idle.Usage(); len(got) != 0 {
		t.Fatalf("pod without metrics kept usage %v", got)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 500 {
			refresh()
		}
	}()
	for {
		select {
		case <-done:
			return
		default:
			if len(api.Usage()) == 0 {
				t.Error("a redraw during the refresh sees no usage")
				<-done
				return
			}
		}
	}
}

// racingStore misses the node, then lets the watch deliver it again before the
// caller can act on the miss.
type racingStore struct {
	cache.Store
	readd func()
}

func (s racingStore) GetByKey(string) (any, bool, error) {
	done := make(chan struct{})
	go func() { defer close(done); s.readd() }()
	select {
	case <-done:
	case <-time.After(100 * time.Millisecond): // the event waits for the caller
	}
	return nil, false, nil
}

type syncedController struct{ cache.Controller }

func (syncedController) HasSynced() bool { return true }

func TestDropUnlistedKeepsAnObjectAddedMeanwhile(t *testing.T) {
	uiModel := newTestUIModel(t)
	cluster := uiModel.Cluster()
	node := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}}
	cluster.AddNode(model.NewNode(node))
	controller := NewPodsController(fake.NewSimpleClientset(), nil, uiModel, labels.Everything(), labels.Everything(), "")

	added := make(chan struct{})
	store := racingStore{readd: func() {
		controller.safeEvent("node add", func() { cluster.AddNode(model.NewNode(node)) })
		close(added)
	}}
	controller.dropUnlisted(context.Background(), store, syncedController{}, func() map[string]func() {
		return map[string]func(){"node-a": func() { cluster.DeleteNode("node-a") }}
	})
	<-added
	if _, ok := cluster.GetNodeByName("node-a"); !ok {
		t.Fatal("the node added again during the cleanup is gone for good")
	}
}
