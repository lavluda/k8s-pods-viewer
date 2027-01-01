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

package awsprice

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/pricing"

	viewerpricing "github.com/lavluda/k8s-pods-viewer/pkg/pricing"
)

func priceListDoc(usd string) string {
	return fmt.Sprintf(`{"terms":{"OnDemand":{"sku.1":{"priceDimensions":{"sku.1.dim":{"pricePerUnit":{"USD":"%s"}}}}}}}`, usd)
}

type fakePricing struct {
	calls    int
	requests []*pricing.GetProductsInput
	docs     []string
	err      error
}

func (f *fakePricing) GetProducts(_ context.Context, params *pricing.GetProductsInput, _ ...func(*pricing.Options)) (*pricing.GetProductsOutput, error) {
	f.calls++
	f.requests = append(f.requests, params)
	if f.err != nil {
		return nil, f.err
	}
	return &pricing.GetProductsOutput{PriceList: f.docs}, nil
}

type fakeSpot struct {
	calls   int
	regions []string
	history []ec2types.SpotPrice
	err     error
}

func (f *fakeSpot) DescribeSpotPriceHistory(_ context.Context, _ *ec2.DescribeSpotPriceHistoryInput, _ ...func(*ec2.Options)) (*ec2.DescribeSpotPriceHistoryOutput, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return &ec2.DescribeSpotPriceHistoryOutput{SpotPriceHistory: f.history}, nil
}

func testProvider(t *testing.T, pricingClient pricingAPI, spotClient spotAPI) *Provider {
	t.Helper()
	p := newProvider("")
	p.newPricing = func(context.Context) (pricingAPI, error) {
		if pricingClient == nil {
			return nil, errors.New("no AWS credentials: not configured")
		}
		return pricingClient, nil
	}
	p.newSpot = func(_ context.Context, region string) (spotAPI, error) {
		if spotClient == nil {
			return nil, errors.New("no AWS credentials: not configured")
		}
		if fake, ok := spotClient.(*fakeSpot); ok {
			fake.regions = append(fake.regions, region)
		}
		return spotClient, nil
	}
	return p
}

func TestProviderEnqueueWakesRefreshLoop(t *testing.T) {
	pricingClient := &fakePricing{docs: []string{priceListDoc("0.1070")}}
	p := testProvider(t, pricingClient, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.run(ctx)

	spec := viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: "eu-west-1a", CapacityType: "on-demand", OS: "linux"}

	// Without a wake, run() would sleep fetchInterval (~15s) after the empty
	// initial refresh. Prices must arrive well before that.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if price, ok := p.HourlyPrice(spec); ok {
			if price != 0.107 {
				t.Fatalf("HourlyPrice() = %v, want 0.107", price)
			}
			if pricingClient.calls < 1 {
				t.Fatalf("GetProducts calls = %d, want at least 1", pricingClient.calls)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("price not available within 2s; enqueue did not wake the refresh loop")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestProviderPricesOnDemandNodeAfterRefresh(t *testing.T) {
	pricingClient := &fakePricing{docs: []string{priceListDoc("0.1070")}}
	p := testProvider(t, pricingClient, nil)
	spec := viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: "eu-west-1a", CapacityType: "on-demand", OS: "linux"}

	if _, ok := p.HourlyPrice(spec); ok {
		t.Fatal("HourlyPrice() = ok before any refresh")
	}

	p.refresh(context.Background())
	price, ok := p.HourlyPrice(spec)
	if !ok || price != 0.107 {
		t.Fatalf("HourlyPrice() = %v, %v; want 0.107, true", price, ok)
	}
	if got := p.Unavailable(); got != "" {
		t.Fatalf("Unavailable() = %q, want empty", got)
	}
	if pricingClient.calls != 1 {
		t.Fatalf("GetProducts calls = %d, want 1", pricingClient.calls)
	}

	// A second node of the same shape must be served from cache.
	if _, ok := p.HourlyPrice(viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: "eu-west-1b", OS: "linux"}); !ok {
		t.Fatal("second node of the same type was not served from cache")
	}
	p.refresh(context.Background())
	if pricingClient.calls != 1 {
		t.Fatalf("GetProducts calls = %d after cached lookup, want 1", pricingClient.calls)
	}

	filters := map[string]string{}
	for _, filter := range pricingClient.requests[0].Filters {
		filters[aws.ToString(filter.Field)] = aws.ToString(filter.Value)
	}
	for field, want := range map[string]string{
		"instanceType":    "m5.large",
		"regionCode":      "eu-west-1",
		"operatingSystem": "Linux",
		"tenancy":         "Shared",
		"capacitystatus":  "Used",
	} {
		if filters[field] != want {
			t.Errorf("filter %s = %q, want %q", field, filters[field], want)
		}
	}
}

func TestProviderPricesSpotNodePerZoneAndOS(t *testing.T) {
	now := time.Now()
	pricingClient := &fakePricing{docs: []string{priceListDoc("0.1070")}}
	spotClient := &fakeSpot{history: []ec2types.SpotPrice{
		{
			AvailabilityZone:   aws.String("eu-west-1a"),
			InstanceType:       ec2types.InstanceType("m5.large"),
			ProductDescription: ec2types.RIProductDescription("Linux/UNIX"),
			SpotPrice:          aws.String("0.0400"),
			Timestamp:          aws.Time(now.Add(-30 * time.Minute)),
		},
		{
			AvailabilityZone:   aws.String("eu-west-1a"),
			InstanceType:       ec2types.InstanceType("m5.large"),
			ProductDescription: ec2types.RIProductDescription("Linux/UNIX"),
			SpotPrice:          aws.String("0.0310"),
			Timestamp:          aws.Time(now),
		},
		{
			AvailabilityZone:   aws.String("eu-west-1b"),
			InstanceType:       ec2types.InstanceType("m5.large"),
			ProductDescription: ec2types.RIProductDescription("Linux/UNIX"),
			SpotPrice:          aws.String("0.0450"),
			Timestamp:          aws.Time(now),
		},
		{
			AvailabilityZone:   aws.String("eu-west-1a"),
			InstanceType:       ec2types.InstanceType("m5.large"),
			ProductDescription: ec2types.RIProductDescription("Windows"),
			SpotPrice:          aws.String("0.0890"),
			Timestamp:          aws.Time(now.Add(time.Second)),
		},
	}}
	p := testProvider(t, pricingClient, spotClient)

	zoneA := viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: "eu-west-1a", CapacityType: "spot", OS: "linux"}
	zoneB := viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: "eu-west-1b", CapacityType: "spot", OS: "linux"}
	windows := zoneA
	windows.OS = "windows"
	p.HourlyPrice(windows)
	p.HourlyPrice(zoneA)
	p.HourlyPrice(zoneB)
	p.refresh(context.Background())

	if price, ok := p.HourlyPrice(zoneA); !ok || price != 0.031 {
		t.Fatalf("zone a price = %v, %v; want 0.031 (newest sample), true", price, ok)
	}
	if price, ok := p.HourlyPrice(zoneB); !ok || price != 0.045 {
		t.Fatalf("zone b price = %v, %v; want 0.045, true", price, ok)
	}
	if price, ok := p.HourlyPrice(windows); !ok || price != 0.089 {
		t.Fatalf("Windows price = %v, %v; want 0.089, true", price, ok)
	}
	if spotClient.calls != 1 {
		t.Fatalf("DescribeSpotPriceHistory calls = %d, want 1 (batched per region)", spotClient.calls)
	}
	if len(spotClient.regions) != 1 || spotClient.regions[0] != "eu-west-1" {
		t.Fatalf("spot client regions = %v, want [eu-west-1]", spotClient.regions)
	}
}

func TestProviderFallsBackToOnDemandWhenSpotUnknown(t *testing.T) {
	pricingClient := &fakePricing{docs: []string{priceListDoc("0.1070")}}
	spotClient := &fakeSpot{err: errors.New("api error UnauthorizedOperation: not authorized to perform ec2:DescribeSpotPriceHistory")}
	p := testProvider(t, pricingClient, spotClient)

	spec := viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: "eu-west-1a", CapacityType: "spot", OS: "linux"}
	p.HourlyPrice(spec)
	p.refresh(context.Background())

	price, ok, fallback := p.HourlyPriceWithFallback(spec)
	if !ok || !fallback || price != 0.107 {
		t.Fatalf("HourlyPriceWithFallback() = %v, %v, %v; want 0.107, true, true", price, ok, fallback)
	}
	// Something is priced, so the tile shows a number rather than a reason.
	if got := p.Unavailable(); got != "" {
		t.Fatalf("Unavailable() = %q, want empty while a price is known", got)
	}
	if got := p.SpotFallbackReason(spec); got != "pricing access denied" {
		t.Fatalf("SpotFallbackReason() = %q, want pricing access denied", got)
	}
	spotClient.err = nil
	clear(p.retry)
	p.refresh(context.Background())
	if got := p.SpotFallbackReason(spec); got != "no Spot rate returned by AWS" {
		t.Fatalf("SpotFallbackReason() = %q, want a missing-rate reason", got)
	}
	spotClient.history = []ec2types.SpotPrice{{
		AvailabilityZone:   aws.String(spec.Zone),
		InstanceType:       ec2types.InstanceType(spec.InstanceType),
		ProductDescription: ec2types.RIProductDescription("Linux/UNIX"),
		SpotPrice:          aws.String("0.0310"),
	}}
	clear(p.retry)
	p.refresh(context.Background())
	if price, known, fallback := p.HourlyPriceWithFallback(spec); !known || fallback || price != 0.031 {
		t.Fatalf("recovered Spot rate = %v, %v, %v; want 0.031, true, false", price, known, fallback)
	}
	if got := p.SpotFallbackReason(spec); got != "" {
		t.Fatalf("SpotFallbackReason() after recovery = %q, want empty", got)
	}
	if pricingClient.calls != 1 {
		t.Fatalf("GetProducts called %d times during Spot retries, want 1", pricingClient.calls)
	}
}

func TestProviderBacksOffFailedLookups(t *testing.T) {
	spec := viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: "eu-west-1a", CapacityType: "spot", OS: "linux"}
	for name, pricingClient := range map[string]*fakePricing{
		"denied":           {err: errors.New("AccessDeniedException")},
		"no matching rate": {},
	} {
		t.Run(name, func(t *testing.T) {
			spotClient := &fakeSpot{}
			p := testProvider(t, pricingClient, spotClient)
			for range 20 {
				p.HourlyPrice(spec)
				p.refresh(context.Background())
			}
			if pricingClient.calls != 1 || spotClient.calls != 1 {
				t.Fatalf("calls during backoff = %d on-demand, %d Spot; want 1 each", pricingClient.calls, spotClient.calls)
			}

			key := onDemandKey(spec)
			for _, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, maxRetryWait, maxRetryWait} {
				p.retry[key] = backoff{wait: p.retry[key].wait}
				p.refresh(context.Background())
				if got := p.retry[key].wait; got != want {
					t.Fatalf("retry wait = %v, want %v", got, want)
				}
			}

			pricingClient.err, pricingClient.docs = nil, []string{priceListDoc("0.1070")}
			clear(p.retry)
			p.refresh(context.Background())
			if price, ok := p.HourlyPrice(spec); !ok || price != 0.107 {
				t.Fatalf("HourlyPrice() after recovery = %v, %v; want 0.107, true", price, ok)
			}
			if _, waiting := p.retry[key]; waiting {
				t.Fatal("backoff was not cleared after a successful lookup")
			}
		})
	}
}

func TestProviderStopsTrustingOldSpotPrice(t *testing.T) {
	spec := viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: "eu-west-1a", CapacityType: "spot", OS: "linux"}
	spotClient := &fakeSpot{err: errors.New("api error ExpiredToken: The security token included in the request is expired")}
	p := testProvider(t, &fakePricing{docs: []string{priceListDoc("0.1070")}}, spotClient)

	p.spot[spotKey(spec)] = entry{price: 0.031, refreshed: time.Now().Add(-spotTTL - time.Minute)}
	p.HourlyPrice(spec)
	p.refresh(context.Background())
	if price, _, fallback := p.HourlyPriceWithFallback(spec); price != 0.031 || fallback {
		t.Fatalf("recent Spot rate = %v, fallback %v; want 0.031 to survive one failed refresh", price, fallback)
	}

	p.spot[spotKey(spec)] = entry{price: 0.031, refreshed: time.Now().Add(-spotMaxAge)}
	if price, ok, fallback := p.HourlyPriceWithFallback(spec); !ok || !fallback || price != 0.107 {
		t.Fatalf("old Spot rate = %v, %v, %v; want the 0.107 fallback", price, ok, fallback)
	}
	if got := p.SpotFallbackReason(spec); got != "AWS credentials expired" {
		t.Fatalf("SpotFallbackReason() = %q, want AWS credentials expired", got)
	}
}

func TestProviderStopsRefreshingNodesNoLongerLookedUp(t *testing.T) {
	spec := viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: "eu-west-1a", OS: "linux"}
	pricingClient := &fakePricing{docs: []string{priceListDoc("0.1070")}}
	p := testProvider(t, pricingClient, nil)

	p.HourlyPrice(spec)
	p.refresh(context.Background())
	p.onDemand[onDemandKey(spec)] = entry{price: 0.107}
	p.tracked[cacheSpec(spec)] = time.Now().Add(-activeWindow - time.Second)
	p.refresh(context.Background())
	if pricingClient.calls != 1 {
		t.Fatalf("GetProducts calls = %d after lookups stopped, want 1", pricingClient.calls)
	}

	p.HourlyPrice(spec)
	p.refresh(context.Background())
	if pricingClient.calls != 2 {
		t.Fatalf("GetProducts calls = %d after lookups resumed, want 2", pricingClient.calls)
	}
}

func TestProviderReportsMissingCredentials(t *testing.T) {
	p := testProvider(t, nil, nil)
	spec := viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: "eu-west-1a", OS: "linux"}

	p.HourlyPrice(spec)
	p.refresh(context.Background())

	if _, ok := p.HourlyPrice(spec); ok {
		t.Fatal("HourlyPrice() = ok without credentials")
	}
	if got := p.Unavailable(); got != "no AWS credentials" {
		t.Fatalf("Unavailable() = %q, want \"no AWS credentials\"", got)
	}
}

func TestProviderIgnoresUnpriceableSpecs(t *testing.T) {
	pricingClient := &fakePricing{docs: []string{priceListDoc("0.1070")}}
	p := testProvider(t, pricingClient, nil)

	if _, ok := p.HourlyPrice(viewerpricing.NodeSpec{Zone: "eu-west-1a"}); ok {
		t.Fatal("HourlyPrice() = ok for a node with no instance type")
	}
	p.refresh(context.Background())
	if pricingClient.calls != 0 {
		t.Fatalf("GetProducts calls = %d, want 0 for unpriceable nodes", pricingClient.calls)
	}
}

func TestLowestOnDemandPriceSkipsZeroDimensions(t *testing.T) {
	price, err := lowestOnDemandPrice([]string{priceListDoc("0.0000"), priceListDoc("0.2000"), priceListDoc("0.1070")})
	if err != nil {
		t.Fatal(err)
	}
	if price != 0.107 {
		t.Fatalf("lowestOnDemandPrice() = %v, want 0.107", price)
	}

	if price, err := lowestOnDemandPrice(nil); err != nil || price != 0 {
		t.Fatalf("lowestOnDemandPrice(nil) = %v, %v; want 0, nil", price, err)
	}
	if _, err := lowestOnDemandPrice([]string{"{not json"}); err == nil {
		t.Fatal("lowestOnDemandPrice() error = nil for malformed JSON")
	}
}

func TestShortReason(t *testing.T) {
	tests := map[string]string{
		"no AWS credentials: profile missing":                      "no AWS credentials",
		"api error AccessDeniedException: pricing:GetProducts":     "pricing access denied",
		"dial tcp 10.0.0.1:443: i/o timeout":                       "pricing API unreachable",
		"operation error Pricing: GetProducts, https response err": "operation error Pricing: GetProducts, h…",
	}
	for message, want := range tests {
		if got := shortReason(errors.New(message)); got != want {
			t.Errorf("shortReason(%q) = %q, want %q", message, got, want)
		}
	}
}

func TestPricingOSMapping(t *testing.T) {
	if got := pricingOS("windows"); got != "Windows" {
		t.Errorf("pricingOS(windows) = %q, want Windows", got)
	}
	if got := pricingOS(""); got != "Linux" {
		t.Errorf("pricingOS(\"\") = %q, want Linux", got)
	}
	if got := spotProductDescription("linux"); got != "Linux/UNIX" {
		t.Errorf("spotProductDescription(linux) = %q, want Linux/UNIX", got)
	}
	if got := spotProductDescription("Windows"); got != "Windows" {
		t.Errorf("spotProductDescription(Windows) = %q, want Windows", got)
	}
}

// pagedSpot returns one page per call and an empty first page, as EC2 may.
type pagedSpot struct {
	pages   [][]ec2types.SpotPrice
	lastErr error
}

func (f *pagedSpot) DescribeSpotPriceHistory(_ context.Context, params *ec2.DescribeSpotPriceHistoryInput, _ ...func(*ec2.Options)) (*ec2.DescribeSpotPriceHistoryOutput, error) {
	index := len(aws.ToString(params.NextToken))
	if f.lastErr != nil && index == len(f.pages)-1 {
		return nil, f.lastErr
	}
	out := &ec2.DescribeSpotPriceHistoryOutput{SpotPriceHistory: f.pages[index]}
	if index+1 < len(f.pages) {
		out.NextToken = aws.String("xxxxxxxx"[:index+1])
	}
	return out, nil
}

func TestProviderReadsAllSpotPricePages(t *testing.T) {
	price := func(zone, usd string) ec2types.SpotPrice {
		return ec2types.SpotPrice{
			AvailabilityZone: aws.String(zone), InstanceType: "m5.large", ProductDescription: "Linux/UNIX",
			SpotPrice: aws.String(usd), Timestamp: aws.Time(time.Now()),
		}
	}
	spot := &pagedSpot{pages: [][]ec2types.SpotPrice{{}, {price("eu-west-1a", "0.03")}, {price("eu-west-1b", "0.04")}}}
	p := testProvider(t, &fakePricing{docs: []string{priceListDoc("0.107")}}, spot)

	specs := map[string]float64{"eu-west-1a": 0.03, "eu-west-1b": 0.04}
	for zone := range specs {
		p.HourlyPrice(viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: zone, CapacityType: "spot", OS: "linux"})
	}
	p.refresh(context.Background())
	for zone, want := range specs {
		got, _, fallback := p.HourlyPriceWithFallback(viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: zone, CapacityType: "spot", OS: "linux"})
		if got != want || fallback {
			t.Fatalf("%s price = %v (fallback %t), want the spot price %v", zone, got, fallback, want)
		}
	}
}

func TestProviderKeepsSpotPagesReadBeforeAFailure(t *testing.T) {
	spot := &pagedSpot{lastErr: errors.New("UnauthorizedOperation"), pages: [][]ec2types.SpotPrice{{{
		AvailabilityZone: aws.String("eu-west-1a"), InstanceType: "m5.large", ProductDescription: "Linux/UNIX",
		SpotPrice: aws.String("0.03"), Timestamp: aws.Time(time.Now()),
	}}, {}}}
	p := testProvider(t, &fakePricing{docs: []string{priceListDoc("0.107")}}, spot)
	read := viewerpricing.NodeSpec{InstanceType: "m5.large", Zone: "eu-west-1a", CapacityType: "spot", OS: "linux"}
	unread := read
	unread.Zone = "eu-west-1b"
	p.HourlyPrice(read)
	p.HourlyPrice(unread)
	p.refresh(context.Background())

	if got, _, fallback := p.HourlyPriceWithFallback(read); got != 0.03 || fallback {
		t.Fatalf("price = %v (fallback %t), want the spot price from the first page", got, fallback)
	}
	if got := p.SpotFallbackReason(unread); got != "pricing access denied" {
		t.Fatalf("SpotFallbackReason() = %q, want the error of the second page", got)
	}
}
