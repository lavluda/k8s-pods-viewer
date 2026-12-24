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
	"sort"
	"strings"

	"github.com/lavluda/k8s-pods-viewer/pkg/pricing"
)

// ClusterCost is the running compute cost of the visible nodes. It covers node
// instances only: control-plane fees, storage, load balancers, and data transfer
// are not part of it.
type ClusterCost struct {
	HourlyUSD  float64
	MonthlyUSD float64
	// PricedNodes is how many of TotalNodes had a known price.
	PricedNodes         int
	TotalNodes          int
	spot                nodeCosts
	onDemand            nodeCosts
	spotFallback        nodeCosts
	nodePrices          map[string]nodePrice
	spotFallbackReasons map[string]struct{}
	// Unavailable is a short reason why pricing is not working, when it is not.
	Unavailable string
}

type nodePrice struct {
	hourlyUSD float64
	fallback  bool
}

type nodeCosts struct {
	count     int
	hourlyUSD float64
}

// Known reports whether at least one node could be priced.
func (c ClusterCost) Known() bool {
	return c.PricedNodes > 0
}

// SetPricing wires a price provider into the cost tile and shows the tile. Pass
// nil to clear the provider and hide the tile. Use SetCostEnabled to start with
// the tile hidden while keeping the provider ready for the `$` shortcut.
func (u *PodsUIModel) SetPricing(provider pricing.Provider) {
	u.pricing = provider
	u.costEnabled = provider != nil
}

// SetCostEnabled shows or hides the cost tile without discarding the provider.
// The panel's `$` shortcut flips this at runtime; `--cost` sets its initial value.
func (u *PodsUIModel) SetCostEnabled(enabled bool) {
	u.costEnabled = enabled && u.pricing != nil
}

// CostEnabled reports whether the cost tile is currently shown.
func (u *PodsUIModel) CostEnabled() bool {
	return u.costEnabled && u.pricing != nil
}

// clusterCost sums the hourly price of the nodes currently visible.
func (u *PodsUIModel) clusterCost(nodes []*Node) ClusterCost {
	cost := ClusterCost{TotalNodes: len(nodes)}
	if u.pricing == nil || !u.costEnabled {
		return cost
	}

	if u.rightPaneWidth() > 0 {
		cost.nodePrices = make(map[string]nodePrice, len(nodes))
	}
	fallbackProvider, reportsFallback := u.pricing.(pricing.FallbackProvider)
	fallbackReporter, reportsReason := u.pricing.(pricing.SpotFallbackReporter)
	supported := 0
	for _, node := range nodes {
		details := node.Details()
		if !platformHasPricing(details) {
			continue
		}
		supported++
		spec := nodePriceSpec(details)
		var price float64
		var known, spotFallback bool
		if reportsFallback {
			price, known, spotFallback = fallbackProvider.HourlyPriceWithFallback(spec)
		} else {
			price, known = u.pricing.HourlyPrice(spec)
		}
		if !known {
			continue
		}
		if cost.nodePrices != nil {
			cost.nodePrices[node.Name()] = nodePrice{hourlyUSD: price, fallback: spotFallback}
		}
		cost.HourlyUSD += price
		cost.PricedNodes++
		bucket := &cost.onDemand
		switch {
		case spotFallback:
			bucket = &cost.spotFallback
			if reportsReason {
				reason := fallbackReporter.SpotFallbackReason(spec)
				if reason == "" {
					reason = "waiting for a Spot rate"
				}
				if cost.spotFallbackReasons == nil {
					cost.spotFallbackReasons = make(map[string]struct{})
				}
				cost.spotFallbackReasons[reason] = struct{}{}
			}
		case spec.Spot():
			bucket = &cost.spot
		}
		bucket.count++
		bucket.hourlyUSD += price
	}
	cost.MonthlyUSD = cost.HourlyUSD * pricing.HoursPerMonth
	switch {
	case supported == 0 && len(nodes) > 0:
		cost.Unavailable = "no priced platform"
	default:
		cost.Unavailable = u.pricing.Unavailable()
	}
	return cost
}

// platformHasPricing reports whether the viewer knows how to price a node. Only
// AWS-backed nodes are priced today; the AWS flag catches Karpenter nodes that
// carry AWS EC2 labels without an EKS nodegroup label or provider ID. Other
// platforms are skipped instead of being sent to the AWS Pricing API as unknown
// instance types.
func platformHasPricing(details NodeDetails) bool {
	if details.AWS {
		return true
	}
	switch details.Platform {
	case "EKS", "AWS":
		return true
	default:
		return false
	}
}

func nodePriceSpec(details NodeDetails) pricing.NodeSpec {
	return pricing.NodeSpec{
		InstanceType: details.InstanceType,
		Region:       details.Region,
		Zone:         details.Zone,
		CapacityType: details.CapacityType,
		OS:           details.OS,
	}
}

// formatHourlyUSD keeps small clusters readable (cents matter at $0.31/hr) while
// large ones stay narrow.
func formatHourlyUSD(usd float64) string {
	switch {
	case usd >= 100:
		return fmt.Sprintf("$%.0f/hr", usd)
	case usd >= 10:
		return fmt.Sprintf("$%.1f/hr", usd)
	case usd > 0 && usd < 0.01:
		return fmt.Sprintf("$%.4f/hr", usd)
	default:
		return fmt.Sprintf("$%.2f/hr", usd)
	}
}

func formatMonthlyUSD(usd float64) string {
	if usd >= 10000 {
		return fmt.Sprintf("$%.1fk/mo", usd/1000)
	}
	return fmt.Sprintf("$%.0f/mo", usd)
}

// costSubLine is the tile's second row: the monthly projection and how much of
// the fleet it covers, or the reason there is no number.
func (c ClusterCost) costSubLine() string {
	if c.Known() {
		return fmt.Sprintf("%s · %d/%d nodes priced", formatMonthlyUSD(c.MonthlyUSD), c.PricedNodes, c.TotalNodes)
	}
	if c.Unavailable != "" {
		return c.Unavailable
	}
	if c.TotalNodes == 0 {
		return "waiting for nodes"
	}
	return "waiting for prices…"
}

func (c ClusterCost) costBreakdown() string {
	rows := append([]string{c.costSubLine()}, c.breakdownRows()...)
	if status := c.fallbackStatus(); status != "" {
		rows = append(rows, status)
	}
	return strings.Join(rows, "\n")
}

func (c ClusterCost) breakdownRows() []string {
	var rows []string
	if c.Known() {
		rows = append(rows,
			fmt.Sprintf("Spot %d · %s", c.spot.count, formatHourlyUSD(c.spot.hourlyUSD)),
			fmt.Sprintf("On-demand %d · %s", c.onDemand.count, formatHourlyUSD(c.onDemand.hourlyUSD)))
	}
	if c.spotFallback.count > 0 {
		rows = append(rows, fmt.Sprintf("Spot at on-demand %d · %s",
			c.spotFallback.count, formatHourlyUSD(c.spotFallback.hourlyUSD)))
	}
	if c.TotalNodes > 0 {
		rows = append(rows, fmt.Sprintf("Unpriced %d", c.TotalNodes-c.PricedNodes))
	}
	return rows
}

func (c ClusterCost) fallbackStatus() string {
	if len(c.spotFallbackReasons) == 0 {
		return ""
	}
	reasons := make([]string, 0, len(c.spotFallbackReasons))
	for reason := range c.spotFallbackReasons {
		reasons = append(reasons, reason)
	}
	sort.Strings(reasons)
	return "Spot fallback · " + strings.Join(reasons, " · ")
}
