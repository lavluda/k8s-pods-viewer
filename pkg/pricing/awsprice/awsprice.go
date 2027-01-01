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

// Package awsprice prices EC2 nodes with the AWS Pricing API (on-demand) and
// EC2 spot price history (spot), using whatever credentials the local
// environment already provides. All calls are read-only.
package awsprice

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/pricing"
	pricingtypes "github.com/aws/aws-sdk-go-v2/service/pricing/types"

	viewerpricing "github.com/lavluda/k8s-pods-viewer/pkg/pricing"
)

const (
	// pricingRegion is where the Pricing API is reachable in the commercial
	// partition; prices themselves are selected with the regionCode filter.
	pricingRegion = "us-east-1"

	// onDemandTTL is long because published on-demand prices change rarely,
	// while spotTTL keeps spot prices close to the live market.
	onDemandTTL = 12 * time.Hour
	spotTTL     = 10 * time.Minute

	// fetchInterval is how often the background loop drains newly seen nodes.
	fetchInterval = 15 * time.Second

	spotLookback = time.Hour

	// spotMaxAge is how long a spot price is trusted when refreshes keep failing.
	spotMaxAge = 30 * time.Minute

	// maxRetryWait caps the growing delay between failed lookups of one price.
	maxRetryWait = 10 * time.Minute

	// activeWindow is how long a node keeps being refreshed after its last
	// lookup, so AWS calls stop when the tile is hidden or the node is gone.
	activeWindow = 30 * time.Second
)

type pricingAPI interface {
	GetProducts(ctx context.Context, params *pricing.GetProductsInput, optFns ...func(*pricing.Options)) (*pricing.GetProductsOutput, error)
}

type spotAPI interface {
	DescribeSpotPriceHistory(ctx context.Context, params *ec2.DescribeSpotPriceHistoryInput, optFns ...func(*ec2.Options)) (*ec2.DescribeSpotPriceHistoryOutput, error)
}

type entry struct {
	price     float64
	refreshed time.Time
}

// backoff delays the next attempt for a price AWS could not supply.
type backoff struct {
	wait  time.Duration
	until time.Time
}

// Provider is an AWS-backed viewerpricing.Provider. Lookups are served from an
// in-memory cache; looked-up nodes are priced by a background loop, so
// the render path never blocks on AWS.
type Provider struct {
	mu           sync.RWMutex
	onDemand     map[string]entry
	spot         map[string]entry
	spotFailures map[string]string
	// retry holds the failed lookups, by price key.
	retry map[string]backoff
	// tracked holds when each spec was last looked up.
	tracked     map[viewerpricing.NodeSpec]time.Time
	unavailable string
	priced      bool
	// wake is a buffered signal so the first lookup of a spec can interrupt
	// the fetch-interval sleep without queuing duplicate refreshes.
	wake chan struct{}

	profile string

	// clientMu guards lazy client construction.
	clientMu   sync.Mutex
	pricing    pricingAPI
	spotByReg  map[string]spotAPI
	newPricing func(ctx context.Context) (pricingAPI, error)
	newSpot    func(ctx context.Context, region string) (spotAPI, error)
}

// New returns a provider and starts its background refresh loop. It never fails:
// credential or permission problems surface through Unavailable so the UI can
// show a reason instead of dying.
func New(ctx context.Context, profile string) *Provider {
	p := newProvider(profile)
	p.newPricing = p.defaultPricingClient
	p.newSpot = p.defaultSpotClient
	go p.run(ctx)
	return p
}

func newProvider(profile string) *Provider {
	return &Provider{
		onDemand:     map[string]entry{},
		spot:         map[string]entry{},
		spotFailures: map[string]string{},
		retry:        map[string]backoff{},
		tracked:      map[viewerpricing.NodeSpec]time.Time{},
		wake:         make(chan struct{}, 1),
		spotByReg:    map[string]spotAPI{},
		profile:      profile,
	}
}

// HourlyPrice implements viewerpricing.Provider.
func (p *Provider) HourlyPrice(spec viewerpricing.NodeSpec) (float64, bool) {
	price, known, _ := p.HourlyPriceWithFallback(spec)
	return price, known
}

// HourlyPriceWithFallback implements viewerpricing.FallbackProvider.
func (p *Provider) HourlyPriceWithFallback(spec viewerpricing.NodeSpec) (float64, bool, bool) {
	if !spec.Priceable() {
		return 0, false, false
	}

	p.mu.Lock()
	price, ok, fallback := p.lookupLocked(spec)
	cached := cacheSpec(spec)
	_, alreadyTracked := p.tracked[cached]
	p.tracked[cached] = time.Now()
	p.mu.Unlock()
	// Wake only for first sighting of a shape so cold-start prices arrive
	// promptly, while refreshes and retries stay on the ticker.
	if !alreadyTracked {
		p.notify()
	}
	return price, ok, fallback
}

// notify wakes the background loop if it is sleeping between refreshes.
func (p *Provider) notify() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Unavailable implements viewerpricing.Provider.
func (p *Provider) Unavailable() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.priced {
		return ""
	}
	return p.unavailable
}

func (p *Provider) SpotFallbackReason(spec viewerpricing.NodeSpec) string {
	if spec.Zone == "" {
		return "missing availability zone"
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.spotFailures[spotKey(spec)]
}

func (p *Provider) lookupLocked(spec viewerpricing.NodeSpec) (float64, bool, bool) {
	if spec.Spot() {
		if e, ok := p.spot[spotKey(spec)]; ok && time.Since(e.refreshed) < spotMaxAge {
			return e.price, true, false
		}
		// Fall through: an on-demand price is a better answer than none, and it
		// is the ceiling of what the spot node can cost.
	}
	if e, ok := p.onDemand[onDemandKey(spec)]; ok {
		return e.price, true, spec.Spot()
	}
	return 0, false, false
}

// run drives the background fetch loop until ctx is done.
func (p *Provider) run(ctx context.Context) {
	ticker := time.NewTicker(fetchInterval)
	defer ticker.Stop()
	for {
		p.refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
			// A new spec was looked up; refresh without waiting out the interval.
		case <-ticker.C:
		}
	}
}

// refresh fetches the missing and expired prices of the nodes still being looked up.
func (p *Provider) refresh(ctx context.Context) {
	onDemandWanted := map[string]viewerpricing.NodeSpec{}
	spotWanted := map[string][]viewerpricing.NodeSpec{}
	now := time.Now()
	p.mu.Lock()
	for spec, seen := range p.tracked {
		if now.Sub(seen) > activeWindow {
			delete(p.tracked, spec)
			continue
		}
		if key := onDemandKey(spec); p.dueLocked(p.onDemand, key, onDemandTTL, now) {
			onDemandWanted[key] = spec
		}
		if spec.Spot() && spec.Zone != "" && p.dueLocked(p.spot, spotKey(spec), spotTTL, now) {
			region := spec.EffectiveRegion()
			spotWanted[region] = append(spotWanted[region], spec)
		}
	}
	p.mu.Unlock()

	for key, spec := range onDemandWanted {
		price, err := p.fetchOnDemand(ctx, spec)
		if err != nil {
			p.recordFailure(fmt.Errorf("on-demand price for %s: %w", spec.InstanceType, err))
		}
		if err != nil || price <= 0 {
			p.mu.Lock()
			p.delayRetryLocked(key)
			p.mu.Unlock()
			continue
		}
		p.store(&p.onDemand, key, price)
	}

	for region, regionSpecs := range spotWanted {
		prices, err := p.fetchSpot(ctx, region, regionSpecs)
		reason := "no Spot rate returned by AWS"
		if err != nil {
			reason = shortReason(err)
			p.recordFailure(fmt.Errorf("spot prices in %s: %w", region, err))
		}
		for key, price := range prices {
			p.store(&p.spot, key, price)
		}
		failed := map[string]struct{}{}
		p.mu.Lock()
		for _, spec := range regionSpecs {
			key := spotKey(spec)
			if _, ok := prices[key]; ok {
				delete(p.spotFailures, key)
			} else {
				p.spotFailures[key] = reason
				failed[key] = struct{}{}
			}
		}
		for key := range failed {
			p.delayRetryLocked(key)
		}
		p.mu.Unlock()
	}
}

// dueLocked reports whether a price has outlived its TTL and may be tried again.
func (p *Provider) dueLocked(cache map[string]entry, key string, ttl time.Duration, now time.Time) bool {
	return now.Sub(cache[key].refreshed) >= ttl && !now.Before(p.retry[key].until)
}

// delayRetryLocked doubles the wait before the next attempt, so a login right
// after startup is noticed quickly while lasting failures stay cheap.
func (p *Provider) delayRetryLocked(key string) {
	wait := min(max(2*p.retry[key].wait, fetchInterval), maxRetryWait)
	p.retry[key] = backoff{wait: wait, until: time.Now().Add(wait)}
}

func (p *Provider) store(cache *map[string]entry, key string, price float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	(*cache)[key] = entry{price: price, refreshed: time.Now()}
	delete(p.retry, key)
	p.priced = true
	p.unavailable = ""
}

func (p *Provider) recordFailure(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.unavailable = shortReason(err)
}

func (p *Provider) fetchOnDemand(ctx context.Context, spec viewerpricing.NodeSpec) (float64, error) {
	client, err := p.pricingClient(ctx)
	if err != nil {
		return 0, err
	}

	filters := []pricingtypes.Filter{
		termFilter("instanceType", spec.InstanceType),
		termFilter("regionCode", spec.EffectiveRegion()),
		termFilter("operatingSystem", pricingOS(spec.OS)),
		termFilter("tenancy", "Shared"),
		termFilter("preInstalledSw", "NA"),
		termFilter("capacitystatus", "Used"),
		termFilter("licenseModel", "No License required"),
	}
	out, err := client.GetProducts(ctx, &pricing.GetProductsInput{
		ServiceCode: aws.String("AmazonEC2"),
		Filters:     filters,
		MaxResults:  aws.Int32(10),
	})
	if err != nil {
		return 0, err
	}
	return lowestOnDemandPrice(out.PriceList)
}

func (p *Provider) fetchSpot(ctx context.Context, region string, specs []viewerpricing.NodeSpec) (map[string]float64, error) {
	client, err := p.spotClient(ctx, region)
	if err != nil {
		return nil, err
	}

	instanceTypes := make([]ec2types.InstanceType, 0, len(specs))
	descriptions := map[string]struct{}{}
	seenType := map[string]struct{}{}
	for _, spec := range specs {
		if _, ok := seenType[spec.InstanceType]; !ok {
			seenType[spec.InstanceType] = struct{}{}
			instanceTypes = append(instanceTypes, ec2types.InstanceType(spec.InstanceType))
		}
		descriptions[spotProductDescription(spec.OS)] = struct{}{}
	}
	products := make([]string, 0, len(descriptions))
	for description := range descriptions {
		products = append(products, description)
	}

	// A page can be empty or end mid-list, so prices are complete after the last one.
	// After a failure the pages read so far still count.
	var history []ec2types.SpotPrice
	var pageErr error
	pages := ec2.NewDescribeSpotPriceHistoryPaginator(client, &ec2.DescribeSpotPriceHistoryInput{
		InstanceTypes:       instanceTypes,
		ProductDescriptions: products,
		StartTime:           aws.Time(time.Now().Add(-spotLookback)),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			pageErr = err
			break
		}
		history = append(history, page.SpotPriceHistory...)
	}

	type sample struct {
		price float64
		when  time.Time
	}
	latest := map[string]sample{}
	for _, item := range history {
		if item.SpotPrice == nil || item.AvailabilityZone == nil {
			continue
		}
		price, err := strconv.ParseFloat(*item.SpotPrice, 64)
		if err != nil || price <= 0 {
			continue
		}
		when := time.Time{}
		if item.Timestamp != nil {
			when = *item.Timestamp
		}
		key := spotRateKey(*item.AvailabilityZone, string(item.InstanceType), string(item.ProductDescription))
		if existing, ok := latest[key]; ok && !when.After(existing.when) {
			continue
		}
		latest[key] = sample{price: price, when: when}
	}

	prices := make(map[string]float64, len(latest))
	for key, s := range latest {
		prices[key] = s.price
	}
	return prices, pageErr
}

func (p *Provider) pricingClient(ctx context.Context) (pricingAPI, error) {
	p.clientMu.Lock()
	defer p.clientMu.Unlock()
	if p.pricing != nil {
		return p.pricing, nil
	}
	client, err := p.newPricing(ctx)
	if err != nil {
		return nil, err
	}
	p.pricing = client
	return client, nil
}

func (p *Provider) spotClient(ctx context.Context, region string) (spotAPI, error) {
	p.clientMu.Lock()
	defer p.clientMu.Unlock()
	if client, ok := p.spotByReg[region]; ok {
		return client, nil
	}
	client, err := p.newSpot(ctx, region)
	if err != nil {
		return nil, err
	}
	p.spotByReg[region] = client
	return client, nil
}

func (p *Provider) defaultPricingClient(ctx context.Context) (pricingAPI, error) {
	cfg, err := p.awsConfig(ctx, pricingRegion)
	if err != nil {
		return nil, err
	}
	return pricing.NewFromConfig(cfg), nil
}

func (p *Provider) defaultSpotClient(ctx context.Context, region string) (spotAPI, error) {
	cfg, err := p.awsConfig(ctx, region)
	if err != nil {
		return nil, err
	}
	return ec2.NewFromConfig(cfg), nil
}

func (p *Provider) awsConfig(ctx context.Context, region string) (aws.Config, error) {
	options := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(region)}
	if strings.TrimSpace(p.profile) != "" {
		options = append(options, awsconfig.WithSharedConfigProfile(p.profile))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return aws.Config{}, err
	}
	if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
		return aws.Config{}, fmt.Errorf("no AWS credentials: %w", err)
	}
	return cfg, nil
}

func termFilter(field, value string) pricingtypes.Filter {
	return pricingtypes.Filter{
		Type:  pricingtypes.FilterTypeTermMatch,
		Field: aws.String(field),
		Value: aws.String(value),
	}
}

// priceDocument is the slice of an AWS price-list product we care about.
type priceDocument struct {
	Terms struct {
		OnDemand map[string]struct {
			PriceDimensions map[string]struct {
				PricePerUnit struct {
					USD string `json:"USD"`
				} `json:"pricePerUnit"`
			} `json:"priceDimensions"`
		} `json:"OnDemand"`
	} `json:"terms"`
}

// lowestOnDemandPrice picks the cheapest non-zero USD on-demand rate in the
// returned products. Zero-price dimensions exist for some SKUs and must not win.
func lowestOnDemandPrice(priceList []string) (float64, error) {
	best := 0.0
	for _, raw := range priceList {
		var doc priceDocument
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			return 0, fmt.Errorf("decode price list: %w", err)
		}
		for _, term := range doc.Terms.OnDemand {
			for _, dimension := range term.PriceDimensions {
				price, err := strconv.ParseFloat(dimension.PricePerUnit.USD, 64)
				if err != nil || price <= 0 {
					continue
				}
				if best == 0 || price < best {
					best = price
				}
			}
		}
	}
	return best, nil
}

func pricingOS(os string) string {
	if strings.EqualFold(os, "windows") {
		return "Windows"
	}
	return "Linux"
}

func spotProductDescription(os string) string {
	if strings.EqualFold(os, "windows") {
		return "Windows"
	}
	return "Linux/UNIX"
}

// cacheSpec drops the fields that do not affect the price lookup so equivalent
// nodes queue once.
func cacheSpec(spec viewerpricing.NodeSpec) viewerpricing.NodeSpec {
	return viewerpricing.NodeSpec{
		InstanceType: spec.InstanceType,
		Region:       spec.EffectiveRegion(),
		Zone:         spec.Zone,
		CapacityType: spec.CapacityType,
		OS:           strings.ToLower(spec.OS),
	}
}

func onDemandKey(spec viewerpricing.NodeSpec) string {
	return strings.Join([]string{spec.EffectiveRegion(), pricingOS(spec.OS), spec.InstanceType}, "|")
}

func spotKey(spec viewerpricing.NodeSpec) string {
	return spotRateKey(spec.Zone, spec.InstanceType, spotProductDescription(spec.OS))
}

func spotRateKey(zone, instanceType, product string) string {
	return zone + "|" + instanceType + "|" + product
}

// shortReason keeps the tile readable: AWS errors are long, and only the head of
// the message tells the user what to fix.
func shortReason(err error) string {
	message := err.Error()
	if idx := strings.Index(message, "\n"); idx > 0 {
		message = message[:idx]
	}
	switch {
	case strings.Contains(message, "no AWS credentials"):
		return "no AWS credentials"
	case strings.Contains(message, "AccessDenied") || strings.Contains(message, "UnauthorizedOperation") || strings.Contains(message, "not authorized"):
		return "pricing access denied"
	case strings.Contains(strings.ToLower(message), "expired"):
		return "AWS credentials expired"
	case strings.Contains(message, "no such host") || strings.Contains(message, "dial tcp"):
		return "pricing API unreachable"
	}
	const limit = 40
	if len(message) > limit {
		message = message[:limit-1] + "…"
	}
	return message
}
