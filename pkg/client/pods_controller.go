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
	"fmt"
	"sync"
	"time"

	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	metricsclientset "k8s.io/metrics/pkg/client/clientset/versioned"

	"github.com/lavluda/k8s-pods-viewer/pkg/model"
)

type PodsController struct {
	kubeClient    kubernetes.Interface
	metricsClient metricsclientset.Interface
	uiModel       *model.PodsUIModel
	nodeSelector  labels.Selector
	podSelector   labels.Selector
	namespace     string
	events        *sync.Mutex // one watch event or cleanup step at a time
}

func NewPodsController(kubeClient kubernetes.Interface, metricsClient metricsclientset.Interface, uiModel *model.PodsUIModel, nodeSelector labels.Selector, podSelector labels.Selector, namespace string) *PodsController {
	return &PodsController{
		kubeClient:    kubeClient,
		metricsClient: metricsClient,
		uiModel:       uiModel,
		nodeSelector:  nodeSelector,
		podSelector:   podSelector,
		namespace:     namespace,
		events:        &sync.Mutex{},
	}
}

func (m PodsController) Start(ctx context.Context) {
	cluster := m.uiModel.Cluster()
	if m.seedNodes(ctx, cluster) {
		if m.canWatchNodes(ctx) {
			m.startNodeWatch(ctx, cluster)
		}
	}
	if m.seedPods(ctx, cluster) {
		if m.canWatchPods(ctx) {
			m.startPodWatch(ctx, cluster)
		}
		m.startPodMetricsPoller(ctx, cluster)
	}
}

func (m PodsController) seedNodes(ctx context.Context, cluster *model.Cluster) bool {
	nodeList, err := m.kubeClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{
		LabelSelector: m.nodeSelector.String(),
	})
	if err != nil {
		if apierrors.IsForbidden(err) {
			cluster.SetNodeDataAvailable(false)
			m.uiModel.SetTransientStatus("Node access forbidden; continuing in pod-only mode.", 30*time.Second)
			return false
		}
		m.uiModel.SetTransientStatus(fmt.Sprintf("Initial node fetch failed: %v", err), 12*time.Second)
		return true
	}

	cluster.SetNodeDataAvailable(true)
	for _, node := range nodeList.Items {
		nodeCopy := node
		n := cluster.AddNode(model.NewNode(&nodeCopy))
		n.Show()
	}
	return true
}

func (m PodsController) seedPods(ctx context.Context, cluster *model.Cluster) bool {
	namespace := m.namespace
	if namespace == "" {
		namespace = v1.NamespaceAll
	}

	podList, err := m.kubeClient.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: m.podSelector.String(),
		FieldSelector: fields.Everything().String(),
	})
	if err != nil {
		if apierrors.IsForbidden(err) {
			scope := fmt.Sprintf("namespace %q", namespace)
			if namespace == v1.NamespaceAll {
				scope = "all namespaces"
			}
			m.uiModel.SetTransientStatus(fmt.Sprintf("Pod access forbidden for %s; grant list/watch pods or choose an allowed --namespace.", scope), 30*time.Second)
			return false
		}
		m.uiModel.SetTransientStatus(fmt.Sprintf("Initial pod fetch failed: %v", err), 12*time.Second)
		return true
	}

	for _, pod := range podList.Items {
		podCopy := pod
		if isTerminalPod(&podCopy) {
			continue
		}
		cluster.AddPod(model.NewPod(&podCopy))
	}
	return true
}

func (m PodsController) canWatchNodes(ctx context.Context) bool {
	watcher, err := m.kubeClient.CoreV1().Nodes().Watch(ctx, metav1.ListOptions{
		LabelSelector: m.nodeSelector.String(),
	})
	if err != nil {
		if apierrors.IsForbidden(err) {
			m.uiModel.SetTransientStatus("Node watch forbidden; showing the initial node snapshot.", 30*time.Second)
			return false
		}
		return true
	}
	watcher.Stop()
	return true
}

func (m PodsController) canWatchPods(ctx context.Context) bool {
	namespace := m.namespace
	if namespace == "" {
		namespace = v1.NamespaceAll
	}
	watcher, err := m.kubeClient.CoreV1().Pods(namespace).Watch(ctx, metav1.ListOptions{
		LabelSelector: m.podSelector.String(),
		FieldSelector: fields.Everything().String(),
	})
	if err != nil {
		if apierrors.IsForbidden(err) {
			m.uiModel.SetTransientStatus("Pod watch forbidden; showing the initial pod snapshot.", 30*time.Second)
			return false
		}
		return true
	}
	watcher.Stop()
	return true
}

func (m PodsController) startNodeWatch(ctx context.Context, cluster *model.Cluster) {
	nodeWatchList := cache.NewFilteredListWatchFromClient(m.kubeClient.CoreV1().RESTClient(), "nodes",
		v1.NamespaceAll, func(options *metav1.ListOptions) {
			options.LabelSelector = m.nodeSelector.String()
		})
	store, nodeController := cache.NewInformer(
		nodeWatchList,
		&v1.Node{},
		time.Second*0,
		cache.ResourceEventHandlerFuncs{
			AddFunc: func(obj interface{}) {
				m.safeEvent("node add", func() {
					node, ok := obj.(*v1.Node)
					if !ok || node == nil {
						panic(fmt.Sprintf("unexpected node add object %T", obj))
					}
					n := cluster.AddNode(model.NewNode(node))
					n.Show()
				})
			},
			DeleteFunc: func(obj interface{}) {
				m.safeEvent("node delete", func() {
					n, ok := unwrapDeletedObject(obj).(*v1.Node)
					if !ok || n == nil {
						panic(fmt.Sprintf("unexpected node delete object %T", obj))
					}
					cluster.DeleteNode(n.Name)
				})
			},
			UpdateFunc: func(_, newObj interface{}) {
				m.safeEvent("node update", func() {
					n, ok := newObj.(*v1.Node)
					if !ok || n == nil {
						panic(fmt.Sprintf("unexpected node update object %T", newObj))
					}
					if !n.DeletionTimestamp.IsZero() && len(n.Finalizers) == 0 {
						cluster.DeleteNode(n.Name)
					} else {
						node, ok := cluster.GetNodeByName(n.Name)
						if ok {
							node.Update(n)
							node.Show()
						}
					}
				})
			},
		},
	)
	go m.runController(ctx, "node watch", nodeController.Run)
	go m.dropUnlisted(ctx, store, nodeController, func() map[string]func() {
		known := map[string]func(){}
		cluster.ForEachNode(func(n *model.Node) {
			name := n.Name()
			known[name] = func() { cluster.DeleteNode(name) }
		})
		return known
	})
}

func (m PodsController) startPodWatch(ctx context.Context, cluster *model.Cluster) {
	namespace := m.namespace
	if namespace == "" {
		namespace = v1.NamespaceAll
	}

	podWatchList := cache.NewFilteredListWatchFromClient(m.kubeClient.CoreV1().RESTClient(), "pods",
		namespace, func(options *metav1.ListOptions) {
			options.LabelSelector = m.podSelector.String()
			options.FieldSelector = fields.Everything().String()
		})

	store, podController := cache.NewInformer(
		podWatchList,
		&v1.Pod{},
		time.Second*0,
		cache.ResourceEventHandlerFuncs{
			AddFunc: func(obj interface{}) {
				m.safeEvent("pod add", func() {
					p, ok := obj.(*v1.Pod)
					if !ok || p == nil {
						panic(fmt.Sprintf("unexpected pod add object %T", obj))
					}
					if isTerminalPod(p) {
						cluster.DeletePod(p.Namespace, p.Name)
					} else {
						cluster.AddPod(model.NewPod(p))
					}
				})
			},
			DeleteFunc: func(obj interface{}) {
				m.safeEvent("pod delete", func() {
					p, ok := unwrapDeletedObject(obj).(*v1.Pod)
					if !ok || p == nil {
						panic(fmt.Sprintf("unexpected pod delete object %T", obj))
					}
					cluster.DeletePod(p.Namespace, p.Name)
				})
			},
			UpdateFunc: func(_, newObj interface{}) {
				m.safeEvent("pod update", func() {
					p, ok := newObj.(*v1.Pod)
					if !ok || p == nil {
						panic(fmt.Sprintf("unexpected pod update object %T", newObj))
					}
					if isTerminalPod(p) {
						cluster.DeletePod(p.Namespace, p.Name)
					} else {
						cluster.AddPod(model.NewPod(p))
					}
				})
			},
		},
	)
	go m.runController(ctx, "pod watch", podController.Run)
	go m.dropUnlisted(ctx, store, podController, func() map[string]func() {
		known := map[string]func(){}
		cluster.ForEachPod(func(p *model.Pod) {
			namespace, name := p.Namespace(), p.Name()
			known[namespace+"/"+name] = func() { cluster.DeletePod(namespace, name) }
		})
		return known
	})
}

// dropUnlisted deletes the objects that went away between the initial fetch and
// the first list of the watch, which never reports them. known returns the delete
// function of every object in the cluster model, by store key.
func (m PodsController) dropUnlisted(ctx context.Context, store cache.Store, controller cache.Controller, known func() map[string]func()) {
	if !cache.WaitForCacheSync(ctx.Done(), controller.HasSynced) {
		return
	}
	for key, drop := range known() {
		// An object added again after the check must also reach the model after drop.
		m.safeEvent("watch cleanup", func() {
			if _, exists, err := store.GetByKey(key); err == nil && !exists {
				drop()
			}
		})
	}
}

func (m PodsController) startPodMetricsPoller(ctx context.Context, cluster *model.Cluster) {
	if m.metricsClient == nil {
		return
	}
	go m.runController(ctx, "metrics poller", func(stopCh <-chan struct{}) {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()

		warned := false
		for {
			if err := m.refreshPodMetrics(ctx, cluster); err != nil {
				if apierrors.IsForbidden(err) {
					m.uiModel.SetTransientStatus("Pod metrics access forbidden; continuing without live usage data.", 30*time.Second)
					return
				}
				if !warned {
					m.uiModel.SetTransientStatus("Pod metrics unavailable; retrying without live usage data...", 10*time.Second)
					warned = true
				}
			} else if warned {
				m.uiModel.SetTransientStatus("Pod metrics reconnected.", 5*time.Second)
				warned = false
			}

			select {
			case <-stopCh:
				return
			case <-ticker.C:
			}
		}
	})
}

func (m PodsController) refreshPodMetrics(ctx context.Context, cluster *model.Cluster) error {
	namespace := m.namespace
	if namespace == "" {
		namespace = v1.NamespaceAll
	}

	metricsList, err := m.metricsClient.MetricsV1beta1().PodMetricses(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: m.podSelector.String(),
	})
	if err != nil {
		return err
	}

	usageByPod := make(map[string]v1.ResourceList, len(metricsList.Items))
	for _, pm := range metricsList.Items {
		usage := v1.ResourceList{}
		for _, c := range pm.Containers {
			for rn, q := range c.Usage {
				existing := usage[rn]
				existing.Add(q)
				usage[rn] = existing
			}
		}
		// Ensure missing resources render as zero rather than stale values.
		if _, ok := usage[v1.ResourceCPU]; !ok {
			usage[v1.ResourceCPU] = resource.MustParse("0")
		}
		if _, ok := usage[v1.ResourceMemory]; !ok {
			usage[v1.ResourceMemory] = resource.MustParse("0")
		}
		usageByPod[pm.Namespace+"/"+pm.Name] = usage
	}
	// Set each pod once: clearing first would let a redraw show and sort by zeros.
	cluster.ForEachPod(func(p *model.Pod) {
		p.SetUsage(usageByPod[p.FullName()])
	})
	return nil
}

func isTerminalPod(p *v1.Pod) bool {
	if !p.DeletionTimestamp.IsZero() {
		return true
	}
	switch p.Status.Phase {
	case v1.PodSucceeded, v1.PodFailed:
		return true
	}
	return false
}

func unwrapDeletedObject(obj interface{}) interface{} {
	if d, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		return d.Obj
	}
	return obj
}

func (m PodsController) safeEvent(name string, fn func()) {
	m.events.Lock()
	defer m.events.Unlock()
	defer func() {
		if recovered := recover(); recovered != nil {
			m.uiModel.SetTransientStatus(fmt.Sprintf("%s failed: %v", name, recovered), 10*time.Second)
		}
	}()
	fn()
}

func (m PodsController) runController(ctx context.Context, name string, run func(stopCh <-chan struct{})) {
	defer func() {
		if recovered := recover(); recovered != nil {
			m.uiModel.SetTransientStatus(fmt.Sprintf("%s crashed: %v", name, recovered), 12*time.Second)
		}
	}()
	run(ctx.Done())
}
