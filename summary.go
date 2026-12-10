package inventarios

import (
	"math/big"
	"sort"
	"strings"
)

// Summarize computes exact rational-arithmetic category and unit summaries over sf.
func Summarize(sf *StockFile) Summary {
	if sf == nil {
		return Summary{ByCategory: []CategorySummary{}, ByUnit: []UnitSummary{}}
	}
	return SummarizeWithValid(sf, isValid(sf))
}

// SummarizeWithValid computes exact rational-arithmetic summaries using a precomputed
// validity flag so callers that already ran CheckLimit avoid validating twice.
func SummarizeWithValid(sf *StockFile, valid bool) Summary {
	if sf == nil {
		return Summary{ByCategory: []CategorySummary{}, ByUnit: []UnitSummary{}}
	}
	sum := Summary{
		Valid:                 valid,
		FileVersion:           sf.Header.FileVersion,
		TaxRegistrationNumber: sf.Header.TaxRegistrationNumber,
		FiscalYear:            sf.Header.FiscalYear,
		EndDate:               sf.Header.EndDate,
		NoStock:               sf.Header.NoStock,
		ItemCount:             len(sf.Stocks),
		ByCategory:            []CategorySummary{},
		ByUnit:                []UnitSummary{},
	}

	type catAgg struct {
		count    int
		hasValue bool
		totalVal *big.Rat
		maxScale int
	}
	type unitAgg struct {
		count    int
		qty      *big.Rat
		qtyScale int
		hasValue bool
		totalVal *big.Rat
		valScale int
	}

	cats := make(map[string]*catAgg)
	units := make(map[string]*unitAgg)
	grandVal := new(big.Rat)
	grandScale := 2

	for _, st := range sf.Stocks {
		ca := cats[st.ProductCategory]
		if ca == nil {
			ca = &catAgg{totalVal: new(big.Rat), maxScale: 2}
			cats[st.ProductCategory] = ca
		}
		ca.count++

		ua := units[st.UnitOfMeasure]
		if ua == nil {
			ua = &unitAgg{qty: new(big.Rat), totalVal: new(big.Rat), valScale: 2}
			units[st.UnitOfMeasure] = ua
		}
		ua.count++
		if q, ok := parseRat(st.ClosingStockQuantity); ok {
			ua.qty.Add(ua.qty, q)
			if sc := decimalScale(st.ClosingStockQuantity); sc > ua.qtyScale {
				ua.qtyScale = sc
			}
		}

		if st.ClosingStockValue != "" {
			if v, ok := parseRat(st.ClosingStockValue); ok {
				sum.ValuedItemCount++
				grandVal.Add(grandVal, v)
				sc := decimalScale(st.ClosingStockValue)
				if sc > grandScale {
					grandScale = sc
				}
				ca.hasValue = true
				ca.totalVal.Add(ca.totalVal, v)
				if sc > ca.maxScale {
					ca.maxScale = sc
				}
				ua.hasValue = true
				ua.totalVal.Add(ua.totalVal, v)
				if sc > ua.valScale {
					ua.valScale = sc
				}
			}
		}
	}

	if sum.ValuedItemCount > 0 {
		sum.TotalValue = formatRatExact(grandVal, grandScale)
	}

	// Emit official categories in statutory order first, then any unknown codes sorted.
	seenCat := make(map[string]bool)
	for _, info := range Categories {
		if ca, ok := cats[info.Code]; ok {
			cs := CategorySummary{
				Category:    info.Code,
				Description: info.Portuguese,
				ItemCount:   ca.count,
			}
			if ca.hasValue {
				cs.TotalValue = formatRatExact(ca.totalVal, ca.maxScale)
			}
			sum.ByCategory = append(sum.ByCategory, cs)
			seenCat[info.Code] = true
		}
	}
	var extraCats []string
	for k := range cats {
		if !seenCat[k] {
			extraCats = append(extraCats, k)
		}
	}
	sort.Strings(extraCats)
	for _, k := range extraCats {
		ca := cats[k]
		cs := CategorySummary{
			Category:    k,
			Description: "Categoria desconhecida",
			ItemCount:   ca.count,
		}
		if ca.hasValue {
			cs.TotalValue = formatRatExact(ca.totalVal, ca.maxScale)
		}
		sum.ByCategory = append(sum.ByCategory, cs)
	}

	unitNames := make([]string, 0, len(units))
	for u := range units {
		unitNames = append(unitNames, u)
	}
	sort.Strings(unitNames)
	for _, u := range unitNames {
		ua := units[u]
		us := UnitSummary{
			UnitOfMeasure: u,
			ItemCount:     ua.count,
			TotalQuantity: formatRatExact(ua.qty, ua.qtyScale),
		}
		if ua.hasValue {
			us.TotalValue = formatRatExact(ua.totalVal, ua.valScale)
		}
		sum.ByUnit = append(sum.ByUnit, us)
	}

	return sum
}

func decimalScale(s string) int {
	if idx := strings.IndexByte(s, '.'); idx >= 0 {
		return len(s) - idx - 1
	}
	return 0
}

func formatRatExact(r *big.Rat, prec int) string {
	if r == nil {
		return "0"
	}
	return r.FloatString(prec)
}
