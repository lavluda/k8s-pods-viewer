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
	"fmt"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/labels"

	"github.com/lavluda/k8s-pods-viewer/pkg/client"
	"github.com/lavluda/k8s-pods-viewer/pkg/model"
)

type runtimeConfig struct {
	style        *model.Style
	nodeSelector labels.Selector
	podSelector  labels.Selector
	resources    []string
	namespace    string
}

func prepareRuntimeConfig(flags Flags) (*runtimeConfig, error) {
	style, err := model.ParseStyle(flags.Style)
	if err != nil {
		return nil, fmt.Errorf("creating style: %w", err)
	}
	if err := style.SetAccent(flags.Accent); err != nil {
		return nil, fmt.Errorf("setting accent: %w", err)
	}
	if err := style.SetDensity(flags.Density); err != nil {
		return nil, fmt.Errorf("setting density: %w", err)
	}
	if err := style.SetBarStyle(flags.BarStyle); err != nil {
		return nil, fmt.Errorf("setting bar style: %w", err)
	}

	nodeSelector, err := labels.Parse(flags.NodeSelector)
	if err != nil {
		return nil, fmt.Errorf("parsing node selector: %w", err)
	}

	podSelector, err := labels.Parse(flags.PodSelector)
	if err != nil {
		return nil, fmt.Errorf("parsing pod selector: %w", err)
	}

	return &runtimeConfig{
		style:        style,
		nodeSelector: nodeSelector,
		podSelector:  podSelector,
		resources: strings.FieldsFunc(flags.Resources, func(r rune) bool {
			return r == ','
		}),
		namespace: normalizeNamespace(flags.Namespace),
	}, nil
}

// newModel creates the UI model and pins the context in flags for the API clients.
func newModel(flags *Flags, runtime *runtimeConfig) *model.PodsUIModel {
	contextName := pinContext(flags)
	m := model.NewPodsUIModel(flags.PodSort, runtime.style)
	m.SetResources(runtime.resources)
	m.SetContextName(contextName)
	m.SetNamespace(runtime.namespace)
	m.SetKubectlConfig(flags.Kubeconfig, flags.Context)
	return m
}

// pinContext fixes the context for the whole session and returns the name to show.
// Pod actions run kubectl, which would otherwise follow a later `kubectl config
// use-context` to another cluster than the one on screen.
func pinContext(flags *Flags) string {
	if name, ok := client.ResolveContext(flags.Kubeconfig, flags.Context); ok {
		flags.Context = name
	}
	return client.ResolveContextName(flags.Kubeconfig, flags.Context)
}

func normalizeNamespace(namespace string) string {
	switch strings.ToLower(strings.TrimSpace(namespace)) {
	case "", "all", "*":
		return ""
	default:
		return strings.TrimSpace(namespace)
	}
}

func configureAWSProfile(profile string) error {
	profile = strings.TrimSpace(profile)
	if profile == "" {
		return nil
	}
	if err := os.Setenv("AWS_PROFILE", profile); err != nil {
		return fmt.Errorf("setting AWS_PROFILE: %w", err)
	}
	return nil
}
