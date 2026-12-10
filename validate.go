package inventarios

import (
	"fmt"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"
)

// ValidateNIF checks whether s is a syntactically valid 9-digit Portuguese NIF/NIPC
// with a valid mod-11 check digit.
func ValidateNIF(s string) bool {
	if len(s) != 9 {
		return false
	}
	var digits [9]int
	for i := 0; i < 9; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
		digits[i] = int(s[i] - '0')
	}
	if digits[0] == 0 {
		return false
	}
	// Official AT prefix rules (1, 2, 3, 5, 6, 8, 45, 70, 71, 72, 74, 75, 77, 78, 79, 90, 91, 98, 99).
	switch digits[0] {
	case 1, 2, 3, 5, 6, 8:
	case 4:
		if digits[1] != 5 {
			return false
		}
	case 7:
		switch digits[1] {
		case 0, 1, 2, 4, 5, 7, 8, 9:
		default:
			return false
		}
	case 9:
		switch digits[1] {
		case 0, 1, 8, 9:
		default:
			return false
		}
	default:
		return false
	}
	sum := 0
	for i := 0; i < 8; i++ {
		sum += digits[i] * (9 - i)
	}
	rem := sum % 11
	check := 0
	if rem >= 2 {
		check = 11 - rem
	}
	return digits[8] == check
}

// Check validates a StockFile against AT's Portaria n.º 2/2015 (1_02) or Portaria n.º 126/2019 (2_01)
// XSD and statutory business rules. It reports all violations in a single pass.
func Check(sf *StockFile) Problems {
	var ps Problems
	if sf == nil {
		return Problems{{Field: "stockFile", Message: "stock file is nil"}}
	}
	add := func(field, msg string) {
		ps = append(ps, Problem{Field: field, Message: msg})
	}

	ver := sf.Header.FileVersion
	switch ver {
	case Version102, Version201:
	default:
		add("header.fileVersion", `must be "1_02" (Portaria 2/2015) or "2_01" (Portaria 126/2019 valued)`)
	}

	if !ValidateNIF(sf.Header.TaxRegistrationNumber) {
		add("header.taxRegistrationNumber", "must be a valid 9-digit Portuguese NIF/NIPC")
	}

	if sf.Header.FiscalYear < 2000 || sf.Header.FiscalYear > 9999 {
		add("header.fiscalYear", "must be a 4-digit year between 2000 and 9999")
	}

	if err := checkDate(sf.Header.EndDate); err != nil {
		add("header.endDate", err.Error())
	}

	if sf.Header.NoStock {
		if len(sf.Stocks) > 0 {
			add("stocks", "must be empty when header.noStock is true")
		}
	} else if len(sf.Stocks) == 0 {
		add("stocks", "must contain at least one product when header.noStock is false")
	}

	seenCodes := make(map[string]int, len(sf.Stocks))
	for i, item := range sf.Stocks {
		prefix := fmt.Sprintf("stocks[%d]", i)

		switch item.ProductCategory {
		case CategoryMercadorias, CategoryMateriasPrimas, CategoryProdutosAcabados,
			CategorySubprodutos, CategoryProdutosEmCurso:
		case CategoryAtivosBiologicos:
			if ver == Version102 {
				add(prefix+".productCategory", `category "B" (ativos biológicos) is only valid in version 2_01`)
			}
		default:
			if ver == Version102 {
				add(prefix+".productCategory", "must be one of M, P, A, S, T")
			} else {
				add(prefix+".productCategory", "must be one of M, P, A, S, T, B")
			}
		}

		checkText(add, prefix+".productCode", item.ProductCode, 1, 60)
		if item.ProductCode != "" {
			if first, dup := seenCodes[item.ProductCode]; dup {
				add(prefix+".productCode", fmt.Sprintf("duplicate product code (first seen at stocks[%d])", first))
			} else {
				seenCodes[item.ProductCode] = i
			}
		}

		checkText(add, prefix+".productDescription", item.ProductDescription, 1, 200)
		checkText(add, prefix+".productNumberCode", item.ProductNumberCode, 1, 60)

		if err := checkDecimal(item.ClosingStockQuantity, true, -1); err != nil {
			add(prefix+".closingStockQuantity", err.Error())
		}

		checkText(add, prefix+".unitOfMeasure", item.UnitOfMeasure, 1, 20)

		if ver == Version201 {
			if item.ClosingStockValue == "" {
				add(prefix+".closingStockValue", "is mandatory in version 2_01 (Portaria n.º 126/2019)")
			} else if err := checkDecimal(item.ClosingStockValue, true, -1); err != nil {
				add(prefix+".closingStockValue", err.Error())
			}
		} else if item.ClosingStockValue != "" {
			// Stock_1_2.xsd defines ClosingStockValue as SAFmonetaryType (xs:decimal, fractionDigits <= 2).
			if err := checkDecimal(item.ClosingStockValue, false, 2); err != nil {
				add(prefix+".closingStockValue", err.Error())
			}
		}
	}

	return ps
}

func checkDate(s string) error {
	if len(s) != 10 {
		return fmt.Errorf("must be a valid YYYY-MM-DD date")
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil || t.Format("2006-01-02") != s {
		return fmt.Errorf("must be a valid YYYY-MM-DD date")
	}
	if t.Year() < 2000 || t.Year() > 9999 {
		return fmt.Errorf("year must be between 2000 and 9999")
	}
	return nil
}

func checkText(add func(string, string), field, s string, minLen, maxLen int) {
	if !utf8.ValidString(s) {
		add(field, "must be valid UTF-8")
		return
	}
	n := utf8.RuneCountInString(s)
	if n < minLen {
		add(field, fmt.Sprintf("is required (minimum %d character)", minLen))
		return
	}
	if n > maxLen {
		add(field, fmt.Sprintf("exceeds maximum length of %d characters", maxLen))
		return
	}
	for _, r := range s {
		if r == 0 || (r < 0x20 && r != '\t' && r != '\n' && r != '\r') {
			add(field, "contains forbidden XML control characters")
			return
		}
	}
}

// checkDecimal validates an XSD xs:decimal string (dot decimal separator, no whitespace/exponents).
// If nonNeg is true, enforces >= 0. If maxFrac >= 0, enforces at most maxFrac digits after '.'.
func checkDecimal(s string, nonNeg bool, maxFrac int) error {
	if s == "" {
		return fmt.Errorf("must be a decimal number")
	}
	if len(s) > 64 {
		return fmt.Errorf("decimal number exceeds maximum length of 64 characters")
	}
	if strings.ContainsRune(s, ',') {
		return fmt.Errorf("must use '.' as decimal separator (not ',')")
	}
	i := 0
	if s[0] == '+' || s[0] == '-' {
		i = 1
	}
	if i >= len(s) {
		return fmt.Errorf("must be a decimal number")
	}
	digits := 0
	dots := 0
	frac := 0
	for ; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			digits++
			if dots == 1 {
				frac++
			}
		} else if c == '.' && dots == 0 {
			dots = 1
		} else {
			return fmt.Errorf("must be a decimal number")
		}
	}
	if digits == 0 {
		return fmt.Errorf("must be a decimal number")
	}
	if maxFrac >= 0 && frac > maxFrac {
		return fmt.Errorf("must have at most %d decimal places", maxFrac)
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return fmt.Errorf("must be a decimal number")
	}
	if nonNeg && r.Sign() < 0 {
		return fmt.Errorf("must be greater than or equal to 0")
	}
	return nil
}

func parseRat(s string) (*big.Rat, bool) {
	if checkDecimal(s, false, -1) != nil {
		return nil, false
	}
	return new(big.Rat).SetString(s)
}
