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
	"maps"
	"strings"
	"sync"
	"time"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

type PodHealthSeverity int

const (
	PodHealthHealthy PodHealthSeverity = iota
	PodHealthWarning
	PodHealthCritical
)

type PodHealth struct {
	Icon     string
	Label    string
	Severity PodHealthSeverity
}

// Pod is our pod model used for internal storage and display
type Pod struct {
	mu    sync.RWMutex
	pod   v1.Pod
	usage v1.ResourceList
}

// NewPod constructs a pod model based off of the K8s pod object
func NewPod(n *v1.Pod) *Pod {
	return &Pod{
		pod:   *n,
		usage: v1.ResourceList{},
	}
}

// Update updates the pod model, replacing it with a shallow copy of the provided pod
func (p *Pod) Update(pod *v1.Pod) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pod = *pod
}

// IsScheduled returns true if the pod has been scheduled to a node
func (p *Pod) IsScheduled() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.pod.Spec.NodeName != ""
}

// NodeName returns the node that the pod is scheduled against, or an empty string
func (p *Pod) NodeName() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.pod.Spec.NodeName
}

// Namespace returns the namespace of the pod
func (p *Pod) Namespace() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.pod.Namespace
}

// Name returns the name of the pod
func (p *Pod) Name() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.pod.Name
}

func (p *Pod) uid() types.UID {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.pod.UID
}

// Containers returns the regular container names in spec order.
func (p *Pod) Containers() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()

	containers := make([]string, 0, len(p.pod.Spec.Containers))
	for _, container := range p.pod.Spec.Containers {
		containers = append(containers, container.Name)
	}
	return containers
}

// FullName returns namespace/name.
func (p *Pod) FullName() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return fmt.Sprintf("%s/%s", p.pod.Namespace, p.pod.Name)
}

// Phase returns the pod phase
func (p *Pod) Phase() v1.PodPhase {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.pod.Status.Phase
}

func (p *Pod) Restarts() int {
	p.mu.RLock()
	defer p.mu.RUnlock()

	restarts := 0
	for _, status := range p.pod.Status.InitContainerStatuses {
		restarts += int(status.RestartCount)
	}
	for _, status := range p.pod.Status.ContainerStatuses {
		restarts += int(status.RestartCount)
	}
	return restarts
}

func (p *Pod) Workload() (kind, name string) {
	p.mu.RLock()
	ownerRefs := append([]metav1.OwnerReference(nil), p.pod.OwnerReferences...)
	labels := map[string]string{}
	for k, v := range p.pod.Labels {
		labels[k] = v
	}
	name = p.pod.Name
	p.mu.RUnlock()

	if owner := controllerOwnerRef(ownerRefs); owner != nil {
		kind = plainText(owner.Kind)
		name = plainText(owner.Name)
		if owner.Kind == "ReplicaSet" {
			// Deployments put the ReplicaSet name suffix in this label. Without it the
			// ReplicaSet has another owner, or none, and there is no Deployment to scale.
			hash := labels["pod-template-hash"]
			if deploymentName, ok := strings.CutSuffix(owner.Name, "-"+hash); ok && hash != "" {
				return "Deployment", deploymentName
			}
		}
		return kind, name
	}

	if appName := firstNonEmpty(labels["app.kubernetes.io/name"], labels["app"]); appName != "" {
		return "App", appName
	}
	return "Pod", name
}

// ownerGroup returns the API group of the pod's controller, "" for the core group.
func (p *Pod) ownerGroup() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	owner := controllerOwnerRef(p.pod.OwnerReferences)
	if owner == nil {
		return ""
	}
	group, _, ok := strings.Cut(owner.APIVersion, "/")
	if !ok {
		return ""
	}
	return group
}

func (p *Pod) Health() PodHealth {
	p.mu.RLock()
	phase := p.pod.Status.Phase
	conditions := append([]v1.PodCondition(nil), p.pod.Status.Conditions...)
	initStatuses := append([]v1.ContainerStatus(nil), p.pod.Status.InitContainerStatuses...)
	containerStatuses := append([]v1.ContainerStatus(nil), p.pod.Status.ContainerStatuses...)
	p.mu.RUnlock()
	ready, readyKnown := podReadyCondition(conditions)

	statuses := make([]v1.ContainerStatus, 0, len(initStatuses)+len(containerStatuses))
	for _, status := range initStatuses {
		// A finished init container is the normal case, not a warning.
		if terminated := status.State.Terminated; terminated != nil && terminated.ExitCode == 0 {
			continue
		}
		statuses = append(statuses, status)
	}
	statuses = append(statuses, containerStatuses...)
	for _, status := range statuses {
		if waiting := status.State.Waiting; waiting != nil {
			label := shortStatusReason(waiting.Reason)
			if isCriticalReason(waiting.Reason) {
				return PodHealth{Icon: "✕", Label: label, Severity: PodHealthCritical}
			}
			return PodHealth{Icon: "◐", Label: label, Severity: PodHealthWarning}
		}
		if terminated := status.State.Terminated; terminated != nil {
			label := shortStatusReason(terminated.Reason)
			if terminated.ExitCode != 0 || isCriticalReason(terminated.Reason) {
				return PodHealth{Icon: "✕", Label: label, Severity: PodHealthCritical}
			}
			return PodHealth{Icon: "◐", Label: label, Severity: PodHealthWarning}
		}
		if terminated := status.LastTerminationState.Terminated; terminated != nil && status.RestartCount > 0 {
			if phase == v1.PodRunning && (!readyKnown || ready) {
				continue
			}
			label := shortStatusReason(terminated.Reason)
			if label == "" {
				label = "Restarting"
			}
			if terminated.Reason == "OOMKilled" {
				return PodHealth{Icon: "✕", Label: "OOMKilled", Severity: PodHealthCritical}
			}
			return PodHealth{Icon: "↻", Label: label, Severity: PodHealthWarning}
		}
	}

	switch phase {
	case v1.PodRunning:
		if readyKnown && !ready {
			return PodHealth{Icon: "◐", Label: "NotReady", Severity: PodHealthWarning}
		}
		return PodHealth{Icon: "●", Label: "Running", Severity: PodHealthHealthy}
	case v1.PodPending:
		return PodHealth{Icon: "◐", Label: "Pending", Severity: PodHealthWarning}
	case v1.PodSucceeded:
		return PodHealth{Icon: "●", Label: "Succeeded", Severity: PodHealthHealthy}
	case v1.PodFailed:
		return PodHealth{Icon: "✕", Label: "Failed", Severity: PodHealthCritical}
	default:
		return PodHealth{Icon: "◐", Label: "Unknown", Severity: PodHealthWarning}
	}
}

func podReadyCondition(conditions []v1.PodCondition) (bool, bool) {
	for _, condition := range conditions {
		if condition.Type == v1.PodReady {
			return condition.Status == v1.ConditionTrue, true
		}
	}
	return false, false
}

// Created returns the pod creation time.
func (p *Pod) Created() time.Time {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.pod.CreationTimestamp.Time
}

// runningContainersLocked returns the containers that run for the life of the pod:
// regular ones and sidecars.
func (p *Pod) runningContainersLocked() []v1.Container {
	var containers []v1.Container
	for _, c := range p.pod.Spec.InitContainers {
		if isSidecar(c) {
			containers = append(containers, c)
		}
	}
	return append(containers, p.pod.Spec.Containers...)
}

func isSidecar(c v1.Container) bool {
	return c.RestartPolicy != nil && *c.RestartPolicy == v1.ContainerRestartPolicyAlways
}

// Requested returns the sum of the resources requested by the pod.
// Also include resources for init containers that are sidecars as described in
// https://kubernetes.io/blog/2023/08/25/native-sidecar-containers .
func (p *Pod) Requested() v1.ResourceList {
	p.mu.RLock()
	defer p.mu.RUnlock()
	requested := v1.ResourceList{}
	for _, c := range p.runningContainersLocked() {
		addResources(requested, c.Resources.Requests)
	}
	if p.pod.Spec.Resources != nil {
		maps.Copy(requested, p.pod.Spec.Resources.Requests)
	}
	requested[v1.ResourcePods] = resource.MustParse("1")
	return requested
}

// scheduledRequests returns what the scheduler reserves on the node, including
// init container steps, pod overhead and an unfinished in-place resize. Same rule
// as PodRequests in k8s.io/component-helpers/resource.
func (p *Pod) scheduledRequests() v1.ResourceList {
	p.mu.RLock()
	defer p.mu.RUnlock()
	spec, status := p.pod.Spec, p.pod.Status

	infeasible := false // the kubelet refused the resize, so the new spec does not count
	for _, c := range status.Conditions {
		if c.Type == v1.PodResizePending {
			infeasible = c.Reason == v1.PodReasonInfeasible
			break
		}
	}
	containerStatuses := map[string]v1.ContainerStatus{}
	for _, cs := range append(append([]v1.ContainerStatus(nil), status.InitContainerStatuses...), status.ContainerStatuses...) {
		containerStatuses[cs.Name] = cs
	}
	allocated := func(c v1.Container) v1.ResourceList {
		if cs := containerStatuses[c.Name]; cs.AllocatedResources != nil {
			return cs.AllocatedResources
		}
		if infeasible {
			return nil
		}
		return c.Resources.Requests
	}
	actuated := func(c v1.Container) v1.ResourceList {
		if cs := containerStatuses[c.Name]; cs.Resources != nil && cs.Resources.Requests != nil {
			return cs.Resources.Requests
		}
		return allocated(c)
	}

	requested := v1.ResourceList{}
	if !infeasible {
		raiseResources(requested, sumRequests(spec, func(c v1.Container) v1.ResourceList { return c.Resources.Requests }))
	}
	if status.AllocatedResources != nil && status.Resources != nil && status.Resources.Requests != nil {
		raiseResources(requested, status.AllocatedResources)
		raiseResources(requested, status.Resources.Requests)
	} else {
		raiseResources(requested, sumRequests(spec, allocated))
		raiseResources(requested, sumRequests(spec, actuated))
	}

	if spec.Resources != nil && len(spec.Resources.Requests) > 0 {
		podLevel := v1.ResourceList{}
		if !infeasible || status.Resources == nil {
			raiseResources(podLevel, spec.Resources.Requests)
		}
		if status.Resources != nil {
			raiseResources(podLevel, status.Resources.Requests)
			raiseResources(podLevel, status.AllocatedResources)
		}
		for rn, q := range podLevel {
			if rn == v1.ResourceCPU || rn == v1.ResourceMemory || strings.HasPrefix(string(rn), v1.ResourceHugePagesPrefix) {
				requested[rn] = q
			}
		}
	}
	addResources(requested, spec.Overhead)
	requested[v1.ResourcePods] = resource.MustParse("1")
	return requested
}

// sumRequests adds up the containers that run together, or takes the largest init
// container step, which includes the sidecars started before it, when that is higher.
// https://kubernetes.io/docs/concepts/workloads/pods/init-containers/#resource-sharing-within-containers
func sumRequests(spec v1.PodSpec, requests func(v1.Container) v1.ResourceList) v1.ResourceList {
	sidecars, steps := v1.ResourceList{}, v1.ResourceList{}
	for _, c := range spec.InitContainers {
		if isSidecar(c) {
			addResources(sidecars, requests(c))
			continue
		}
		step := v1.ResourceList{}
		addResources(step, sidecars)
		addResources(step, requests(c))
		raiseResources(steps, step)
	}
	for _, c := range spec.Containers {
		addResources(sidecars, requests(c))
	}
	raiseResources(sidecars, steps)
	return sidecars
}

// raiseResources sets lhs = max(lhs, rhs)
func raiseResources(lhs, rhs v1.ResourceList) {
	for rn, q := range rhs {
		if existing, ok := lhs[rn]; !ok || q.Cmp(existing) > 0 {
			lhs[rn] = q.DeepCopy()
		}
	}
}

// Limits returns the sum of the resources limited by the pod.
// Includes sidecar-style init containers. A resource that one of the containers
// may use without a limit has no pod limit.
func (p *Pod) Limits() v1.ResourceList {
	p.mu.RLock()
	defer p.mu.RUnlock()
	limits := v1.ResourceList{}
	containers := p.runningContainersLocked()
	for _, c := range containers {
		addResources(limits, c.Resources.Limits)
	}
	for _, rn := range []v1.ResourceName{v1.ResourceCPU, v1.ResourceMemory, v1.ResourceEphemeralStorage} {
		for _, c := range containers {
			if limit := c.Resources.Limits[rn]; limit.IsZero() {
				delete(limits, rn)
			}
		}
	}
	if p.pod.Spec.Resources != nil {
		maps.Copy(limits, p.pod.Spec.Resources.Limits)
	}
	return limits
}

func (p *Pod) SetUsage(usage v1.ResourceList) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.usage = v1.ResourceList{}
	for rn, q := range usage {
		p.usage[rn] = q.DeepCopy()
	}
}

func (p *Pod) ClearUsage() {
	p.SetUsage(v1.ResourceList{})
}

func (p *Pod) Usage() v1.ResourceList {
	p.mu.RLock()
	defer p.mu.RUnlock()
	usage := v1.ResourceList{}
	for rn, q := range p.usage {
		usage[rn] = q.DeepCopy()
	}
	return usage
}

func controllerOwnerRef(ownerRefs []metav1.OwnerReference) *metav1.OwnerReference {
	for _, owner := range ownerRefs {
		if owner.Controller != nil && *owner.Controller {
			ownerCopy := owner
			return &ownerCopy
		}
	}
	if len(ownerRefs) == 0 {
		return nil
	}
	owner := ownerRefs[0]
	return &owner
}

func isCriticalReason(reason string) bool {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return false
	}
	if strings.Contains(reason, "BackOff") || strings.Contains(reason, "Error") {
		return true
	}
	switch reason {
	case "CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull", "CreateContainerConfigError", "OOMKilled", "RunContainerError":
		return true
	default:
		return false
	}
}

func shortStatusReason(reason string) string {
	switch reason {
	case "":
		return ""
	case "CrashLoopBackOff":
		return "CrashLoop"
	case "ImagePullBackOff", "ErrImagePull":
		return "ImagePull"
	case "CreateContainerConfigError":
		return "ConfigError"
	default:
		return plainText(reason)
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
