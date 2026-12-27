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
	"sync"

	v1 "k8s.io/api/core/v1"
)

type Cluster struct {
	mu                sync.RWMutex
	nodes             map[string]*Node
	pods              map[objectKey]*Pod
	resources         []v1.ResourceName
	nodeDataAvailable bool
}

func NewCluster() *Cluster {
	return &Cluster{
		nodes:             map[string]*Node{},
		pods:              map[objectKey]*Pod{},
		resources:         []v1.ResourceName{v1.ResourceCPU},
		nodeDataAvailable: true,
	}
}

func (c *Cluster) SetNodeDataAvailable(available bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nodeDataAvailable = available
}

func (c *Cluster) NodeDataAvailable() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.nodeDataAvailable
}

func (c *Cluster) AddNode(node *Node) *Node {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Nodes are keyed by name: providerID can be empty at registration and
	// filled in later, which would strand the node under a stale key.
	if existing, ok := c.nodes[node.Name()]; ok {
		existing.Update(&node.node)
		return existing
	}

	c.nodes[node.Name()] = node
	// Pods and nodes are watched separately, so pods can arrive first.
	for _, p := range c.pods {
		if p.NodeName() == node.Name() {
			node.BindPod(p)
		}
	}
	return node
}

func (c *Cluster) DeleteNode(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.nodes[name]
	if !ok {
		return
	}
	var podsToDelete []objectKey
	for k, p := range c.pods {
		if p.NodeName() == n.node.Name {
			podsToDelete = append(podsToDelete, k)
		}
	}
	for _, k := range podsToDelete {
		delete(c.pods, k)
	}
	delete(c.nodes, name)
}

func (c *Cluster) ForEachNode(f func(n *Node)) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, n := range c.nodes {
		f(n)
	}
}

func (c *Cluster) ForEachPod(f func(p *Pod)) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, p := range c.pods {
		f(p)
	}
}

func (c *Cluster) GetNodeByName(name string) (*Node, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n, ok := c.nodes[name]
	return n, ok
}

// AddPod adds the pod, or replaces the known pod of the same name. Live usage is
// kept when it is still the same pod.
func (c *Cluster) AddPod(pod *Pod) (totalPods int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := objectKey{namespace: pod.Namespace(), name: pod.Name()}
	if old, ok := c.pods[key]; ok && old != pod {
		if old.uid() == pod.uid() && len(pod.Usage()) == 0 {
			pod.SetUsage(old.Usage())
		}
		if n, ok := c.nodes[old.NodeName()]; ok && old.NodeName() != pod.NodeName() {
			n.DeletePod(key.namespace, key.name)
		}
	}
	c.pods[key] = pod
	if n, ok := c.nodes[pod.NodeName()]; ok {
		n.BindPod(pod)
	}
	return len(c.pods)
}

func (c *Cluster) DeletePod(namespace, name string) (totalPods int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := objectKey{namespace: namespace, name: name}
	if p, ok := c.pods[key]; ok {
		if n, ok := c.nodes[p.NodeName()]; ok {
			n.DeletePod(namespace, name)
		}
	}
	delete(c.pods, key)
	return len(c.pods)
}

func (c *Cluster) GetPod(namespace string, name string) (*Pod, bool) {
	c.mu.Lock()
	pod, ok := c.pods[objectKey{namespace: namespace, name: name}]
	c.mu.Unlock()
	return pod, ok
}

func (c *Cluster) VisiblePods() []*Pod {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var pods []*Pod
	for _, p := range c.pods {
		if c.nodeDataAvailable && p.NodeName() != "" {
			visible, found := c.visibleNodeForNameLocked(p.NodeName())
			if !found || !visible {
				continue
			}
		}
		pods = append(pods, p)
	}
	return pods
}

func (c *Cluster) Stats() Stats {
	c.mu.RLock()
	defer c.mu.RUnlock()
	st := Stats{
		AllocatableResources: v1.ResourceList{},
		UsedResources:        v1.ResourceList{},
		PodsByPhase:          map[v1.PodPhase]int{},
	}

	for _, p := range c.pods {
		if c.nodeDataAvailable && p.NodeName() != "" {
			visible, found := c.visibleNodeForNameLocked(p.NodeName())
			if !found || !visible {
				continue
			}
		}

		st.TotalPods++
		st.PodsByPhase[p.Phase()]++
		if p.NodeName() != "" {
			st.BoundPodCount++
		}
	}

	for _, n := range c.nodes {
		if !n.Visible() {
			continue
		}
		st.NumNodes++
		st.Nodes = append(st.Nodes, n)
		addResources(st.AllocatableResources, n.Allocatable())
		addResources(st.UsedResources, n.Used())
	}
	return st
}

func (c *Cluster) visibleNodeForNameLocked(nodeName string) (bool, bool) {
	n, ok := c.nodes[nodeName]
	if !ok {
		return false, false
	}
	return n.Visible(), true
}

// addResources sets lhs = lhs + rhs
func addResources(lhs v1.ResourceList, rhs v1.ResourceList) {
	for rn, q := range rhs {
		existing := lhs[rn]
		existing.Add(q)
		lhs[rn] = existing
	}
}
