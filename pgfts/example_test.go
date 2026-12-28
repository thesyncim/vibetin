package pgfts_test

import (
	"fmt"

	"github.com/thesyncim/vibetin/pgfts"
)

func ExampleMatch() {
	var v pgfts.TSVector
	pgfts.ToTSVectorInto(&v, pgfts.ConfigEnglish, "The quick brown foxes jumped over the lazy dogs")

	var q pgfts.TSQuery
	if err := pgfts.ToTSQueryInto(&q, pgfts.ConfigEnglish, "fox & jumping"); err != nil {
		panic(err)
	}
	fmt.Printf("match=%v ranked=%v\n", pgfts.Match(&v, &q), pgfts.Rank(&v, &q, [4]float32{0.1, 0.2, 0.4, 1.0}, 0) > 0)
	// Output:
	// match=true ranked=true
}
