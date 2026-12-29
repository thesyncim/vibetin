package exacttrie_test

import (
	"fmt"

	"github.com/thesyncim/vibetin/exacttrie"
	"github.com/thesyncim/vibetin/termleaf"
)

func ExampleCompile() {
	plan, err := exacttrie.Compile([][]string{
		{"/tenant"},
		{"/tenant", "/meta/region"},
		{"/meta/region"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Printf("indexes=%d cols=%d dagNodes=%d flat=%v\n",
		plan.IndexCount(), plan.ColCount(), plan.DAGNodeCount(), plan.IsFlatOnly())
	// Output:
	// indexes=3 cols=2 dagNodes=3 flat=false
}

func ExamplePlan_PlanMutationInto() {
	plan, err := exacttrie.Compile([][]string{
		{"/tenant"},
		{"/tenant", "/meta/region"},
		{"/meta/region"},
	})
	if err != nil {
		panic(err)
	}
	oldDoc := []byte(`{"tenant":"acme","meta":{"region":"us-east-1"}}`)
	newDoc := []byte(`{"tenant":"acme","meta":{"region":"eu-central-1"}}`)

	var sc exacttrie.TermScratch
	var adds, dels int
	evaluated, err := plan.PlanMutationInto(oldDoc, newDoc, true, false, &sc, func(_ int, term []byte, add bool) error {
		if !termleaf.ValidKey(term) {
			return fmt.Errorf("invalid key")
		}
		if add {
			adds++
		} else {
			dels++
		}
		return nil
	})
	if err != nil {
		panic(err)
	}
	fmt.Printf("evaluated=%d adds=%d dels=%d\n", evaluated, adds, dels)
	// Output:
	// evaluated=2 adds=2 dels=2
}

func ExampleOrderBuckets() {
	k1, _ := termleaf.AppendKey(nil, []termleaf.KeyComponent{
		{Kind: termleaf.KindString, Direction: termleaf.Ascending, JSON: []byte(`"alpha"`)},
	})
	k2, _ := termleaf.AppendKey(nil, []termleaf.KeyComponent{
		{Kind: termleaf.KindString, Direction: termleaf.Ascending, JSON: []byte(`"beta"`)},
	})
	var sc exacttrie.BucketScratch
	sc.Add(k2, 2)
	sc.Add(k1, 1)
	p0, ks0 := sc.Build()

	order, err := exacttrie.OrderBuckets([]exacttrie.Bucket{{ID: 0, Postings: p0, Keys: ks0}})
	if err != nil {
		panic(err)
	}
	fmt.Printf("ranges=%d items=%d\n", len(order.Ranges), len(order.Ranges[0].Items))
	// Output:
	// ranges=1 items=2
}
