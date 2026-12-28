package trgm_test

import (
	"fmt"

	"github.com/thesyncim/vibetin/trgm"
)

func ExampleTrigramIndex_SearchTopKInto() {
	idx := trgm.New(trgm.Config{})
	idx.Insert(1, "postgresql")
	idx.Insert(2, "postmaster")
	idx.Insert(3, "sqlite")

	scratch := trgm.NewSearchScratch()
	hits := idx.SearchTopKInto("postgres", 2, nil, scratch)
	for _, h := range hits {
		fmt.Printf("doc=%d\n", h.DocID)
	}
	// Output:
	// doc=1
	// doc=2
}
