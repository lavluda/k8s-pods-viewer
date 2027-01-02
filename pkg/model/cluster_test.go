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

	"github.com/lavluda/k8s-pods-viewer/pkg/model"
)

func TestClusterAddNode(t *testing.T) {
	cluster := model.NewCluster()

	if got := len(cluster.Stats().Nodes); got != 0 {
		t.Errorf("expected 0 nodes, got %d", got)
	}
	nodeCount := 0
	cluster.ForEachNode(func(n *model.Node) {
		nodeCount++
	})
	if got := nodeCount; got != 0 {
		t.Errorf("expected to iterate over 0 nodes, had %d", got)
	}

	n := testNode("mynode")
	node := model.NewNode(n)
	cluster.AddNode(node)

	// doesn't show not-visible node
	if got := len(cluster.Stats().Nodes); got != 0 {
		t.Errorf("expected 0 nodes, got %d", got)
	}

	// but is iterable
	cluster.ForEachNode(func(n *model.Node) {
		nodeCount++
	})
	if got := nodeCount; got != 1 {
		t.Errorf("expected to iterate over 1 node, had %d", got)
	}

	// making the node visible causes it to appear in stats
	node.Show()
	if got := len(cluster.Stats().Nodes); got != 1 {
		t.Errorf("expected 1 nodes, got %d", got)

	}

}

func TestClusterNodeSurvivesLateProviderID(t *testing.T) {
	cluster := model.NewCluster()

	// Nodes register before the cloud controller fills in spec.providerID.
	cluster.AddNode(model.NewNode(testNode("mynode")))

	n := testNode("mynode")
	n.Spec.ProviderID = "aws:///us-east-1a/i-0abc"
	n.Status.Allocatable = v1.ResourceList{"cpu": resource.MustParse("4")}
	cluster.AddNode(model.NewNode(n))

	count := 0
	cluster.ForEachNode(func(*model.Node) { count++ })
	if count != 1 {
		t.Fatalf("expected 1 node after providerID update, got %d", count)
	}
	node, ok := cluster.GetNodeByName("mynode")
	if !ok {
		t.Fatal("expected to find node by name")
	}
	if got := node.ProviderID(); got != "aws:///us-east-1a/i-0abc" {
		t.Errorf("ProviderID() = %q, want the updated value", got)
	}
	if got := node.Allocatable()["cpu"]; got.Cmp(resource.MustParse("4")) != 0 {
		t.Errorf("allocatable cpu = %s, want 4", got.String())
	}

	cluster.DeleteNode("mynode")
	if _, ok := cluster.GetNodeByName("mynode"); ok {
		t.Errorf("expected to not find node after deletion")
	}
}

func TestClusterGetNodeByName(t *testing.T) {
	cluster := model.NewCluster()

	_, ok := cluster.GetNodeByName("mynode")
	if ok {
		t.Errorf("expected to not find node")
	}
	n := testNode("mynode")
	node := model.NewNode(n)
	cluster.AddNode(node)

	_, ok = cluster.GetNodeByName("mynode")
	if !ok {
		t.Errorf("expected to find node by name")
	}
}

func TestClusterUpdateNode(t *testing.T) {
	cluster := model.NewCluster()

	n1 := testNode("mynode")
	n1.Status.Allocatable = v1.ResourceList{
		"cpu": resource.MustParse("1"),
	}
	node1 := model.NewNode(n1)
	node1.Show()
	cluster.AddNode(node1)

	if got := cluster.Stats().AllocatableResources["cpu"]; got.Cmp(resource.MustParse("1")) != 0 {
		t.Errorf("expected total CPU = 1, got %s", got.String())
	}

	// simulate a node update
	n2 := testNode("mynode")
	n2.Status.Allocatable = v1.ResourceList{
		"cpu": resource.MustParse("2"),
	}
	node2 := model.NewNode(n2)
	node2.Show()
	cluster.AddNode(node2)

	if got := cluster.Stats().AllocatableResources["cpu"]; got.Cmp(resource.MustParse("2")) != 0 {
		t.Errorf("expected total CPU = 2, got %s", got.String())
	}

}

func TestClusterAddPod(t *testing.T) {
	cluster := model.NewCluster()

	n := testNode("mynode")
	n.Spec.ProviderID = "mynode-id"
	node := model.NewNode(n)
	node.Show()
	cluster.AddNode(node)

	if got := cluster.Stats().TotalPods; got != 0 {
		t.Errorf("expected 0 pods, got %d", got)
	}
	if got := cluster.Stats().UsedResources["cpu"]; got.Cmp(resource.MustParse("0")) != 0 {
		t.Errorf("expected 0 CPU used, got %s", got.String())
	}

	p := testPod("default", "mypod")
	p.Spec.NodeName = n.Name
	pod := model.NewPod(p)
	cluster.AddPod(pod)

	if got := cluster.Stats().TotalPods; got != 1 {
		t.Errorf("expected 0 pods, got %d", got)
	}

	if got := cluster.Stats().UsedResources["cpu"]; got.Cmp(resource.MustParse("2")) != 0 {
		t.Errorf("expected 2 CPU used, got %s", got.String())
	}

	// deleting the pod should remove the usage
	cluster.DeletePod("default", "mypod")
	if got := cluster.Stats().TotalPods; got != 0 {
		t.Errorf("expected 0 pods, got %d", got)
	}
	if got := cluster.Stats().UsedResources["cpu"]; got.Cmp(resource.MustParse("0")) != 0 {
		t.Errorf("expected 0 CPU used, got %s", got.String())
	}

}

func TestClusterDeleteNodeHidesPods(t *testing.T) {
	cluster := model.NewCluster()

	// add a node and pod bound to that node
	n := testNode("mynode")
	n.Spec.ProviderID = "mynode-id"
	node := model.NewNode(n)
	node.Show()
	cluster.AddNode(node)

	p := testPod("default", "mypod")
	p.Spec.NodeName = n.Name
	pod := model.NewPod(p)
	cluster.AddPod(pod)

	// verify we are tracking usage
	if got := cluster.Stats().TotalPods; got != 1 {
		t.Errorf("expected 0 pods, got %d", got)
	}

	if got := cluster.Stats().UsedResources["cpu"]; got.Cmp(resource.MustParse("2")) != 0 {
		t.Errorf("expected 2 CPU used, got %s", got.String())
	}

	// deleting the node should hide its pods and clear all of their usage
	cluster.DeleteNode("mynode")

	if got := cluster.Stats().TotalPods; got != 0 {
		t.Errorf("expected 0 pods, got %d", got)
	}
	if got := cluster.Stats().UsedResources["cpu"]; got.Cmp(resource.MustParse("0")) != 0 {
		t.Errorf("expected 0 CPU used, got %s", got.String())
	}

}

func TestClusterPodsReturnWithTheirNode(t *testing.T) {
	cluster := model.NewCluster()
	addNode := func() { cluster.AddNode(model.NewNode(testNode("mynode"))).Show() }
	addNode()
	for _, name := range []string{"stays", "deleted"} {
		p := testPod("default", name)
		p.Spec.NodeName = "mynode"
		cluster.AddPod(model.NewPod(p))
	}

	cluster.DeleteNode("mynode")
	if got := len(cluster.VisiblePods()); got != 0 {
		t.Fatalf("VisiblePods() without the node = %d, want 0", got)
	}
	if st := cluster.Stats(); st.TotalPods != 0 || st.BoundPodCount != 0 || len(st.PodsByPhase) != 0 || len(st.UsedResources) != 0 {
		t.Fatalf("Stats() without the node still counts its pods: %+v", st)
	}
	// The pod watch goes on while the node is away.
	cluster.DeletePod("default", "deleted")

	addNode()
	pods := cluster.VisiblePods()
	if len(pods) != 1 || pods[0].Name() != "stays" {
		t.Fatalf("VisiblePods() after the node came back = %v, want only the running pod", pods)
	}
	if got := cluster.Stats().UsedResources["cpu"]; got.Cmp(resource.MustParse("2")) != 0 {
		t.Fatalf("requests after the node came back = %s, want 2", got.String())
	}
}

func TestClusterShowsScheduledPodsWhenNodeDataUnavailable(t *testing.T) {
	cluster := model.NewCluster()
	cluster.SetNodeDataAvailable(false)

	p := testPod("default", "mypod")
	p.Spec.NodeName = "node-without-read-access"
	cluster.AddPod(model.NewPod(p))

	if got := len(cluster.VisiblePods()); got != 1 {
		t.Fatalf("VisiblePods() = %d pods, want 1 in pod-only mode", got)
	}
	if got := cluster.Stats().TotalPods; got != 1 {
		t.Fatalf("Stats().TotalPods = %d, want 1 in pod-only mode", got)
	}
}

func TestClusterBindsPodsSeenBeforeTheirNode(t *testing.T) {
	cluster := model.NewCluster()
	pod := testPod("default", "mypod")
	pod.Spec.NodeName = "mynode"
	cluster.AddPod(model.NewPod(pod))

	node := cluster.AddNode(model.NewNode(testNode("mynode")))
	if got := node.NumPods(); got != 1 {
		t.Fatalf("NumPods() = %d, want 1", got)
	}
}

func TestClusterAddPodReplacesKnownPod(t *testing.T) {
	cluster := model.NewCluster()
	oldNode := cluster.AddNode(model.NewNode(testNode("old")))
	newNode := cluster.AddNode(model.NewNode(testNode("new")))

	pod := testPod("default", "web-0")
	pod.UID = "1"
	pod.Spec.NodeName = "old"
	seeded := model.NewPod(pod)
	cluster.AddPod(seeded)
	seeded.SetUsage(v1.ResourceList{v1.ResourceCPU: resource.MustParse("300m")})

	// An in-place resize changes the requests of a bound pod.
	resized := pod.DeepCopy()
	resized.Spec.Containers[0].Resources.Requests[v1.ResourceCPU] = resource.MustParse("3")
	cluster.AddPod(model.NewPod(resized))
	if got := oldNode.Used()[v1.ResourceCPU]; got.Cmp(resource.MustParse("4")) != 0 {
		t.Fatalf("Used() after resize = %s, want 4", got.String())
	}
	current, _ := cluster.GetPod("default", "web-0")
	if got := current.Usage()[v1.ResourceCPU]; got.Cmp(resource.MustParse("300m")) != 0 {
		t.Fatalf("Usage() after update = %s, want 300m", got.String())
	}

	// A relist can replace a pod with a new one of the same name elsewhere.
	recreated := resized.DeepCopy()
	recreated.UID = "2"
	recreated.Spec.NodeName = "new"
	cluster.AddPod(model.NewPod(recreated))
	if oldNode.NumPods() != 0 || newNode.NumPods() != 1 {
		t.Fatalf("pods on old/new node = %d/%d, want 0/1", oldNode.NumPods(), newNode.NumPods())
	}
	current, _ = cluster.GetPod("default", "web-0")
	if got := current.Usage(); len(got) != 0 {
		t.Fatalf("new pod inherited usage %v", got)
	}
}
