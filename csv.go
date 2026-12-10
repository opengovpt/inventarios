package inventarios

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"strings"
	"unicode/utf8"
)

var (
	csvHeader102 = []string{
		"ProductCategory", "ProductCode", "ProductDescription",
		"ProductNumberCode", "ClosingStockQuantity", "UnitOfMeasure",
	}
	csvHeader201 = []string{
		"ProductCategory", "ProductCode", "ProductDescription",
		"ProductNumberCode", "ClosingStockQuantity", "UnitOfMeasure", "ClosingStockValue",
	}
)

// ReadCSV parses an AT Comunicação de Inventários CSV text file (Portaria n.º 2/2015 Art. 5.º
// and Portaria n.º 126/2019: ';' field separator, ',' decimal separator).
// Because CSV carries no header metadata, callers pass header (if header.FileVersion is empty,
// it is inferred as 2_01 for 7 columns or 1_02 for 6 columns).
func ReadCSV(r io.Reader, header StockHeader) (*StockFile, error) {
	return ReadCSVMax(r, header, DefaultMaxBytes)
}

// ReadCSVMax parses an AT CSV inventory file with a custom byte cap.
func ReadCSVMax(r io.Reader, header StockHeader, maxBytes int64) (*StockFile, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	limit := maxBytes + 1
	if maxBytes == math.MaxInt64 {
		limit = math.MaxInt64
	}
	raw, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformedCSV, err)
	}
	if maxBytes < math.MaxInt64 && int64(len(raw)) > maxBytes {
		return nil, ErrTooLarge
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if bytes.IndexByte(raw, 0) >= 0 {
		return nil, fmt.Errorf("%w: CSV contains NUL bytes", ErrMalformedCSV)
	}
	var text string
	if utf8.Valid(raw) {
		text = string(raw)
	} else {
		dec, err := decodeSingleByte(raw, cp1252Table)
		if err != nil {
			return nil, fmt.Errorf("%w: CSV is neither valid UTF-8 nor valid Windows-1252", ErrMalformedCSV)
		}
		text = string(dec)
	}

	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")

	// Trim trailing empty lines.
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("%w: empty CSV file", ErrMalformedCSV)
	}

	cols := strings.Split(lines[0], ";")
	for i := range cols {
		cols[i] = strings.TrimSpace(cols[i])
	}
	var detectedVer string
	switch {
	case equalCols(cols, csvHeader201):
		detectedVer = Version201
	case equalCols(cols, csvHeader102):
		detectedVer = Version102
	default:
		return nil, fmt.Errorf("%w: first line must be AT header (6 columns for 1_02 or 7 columns with ClosingStockValue for 2_01, separated by ';')", ErrMalformedCSV)
	}

	if header.FileVersion == "" {
		header.FileVersion = detectedVer
	} else if header.FileVersion != detectedVer {
		return nil, fmt.Errorf("%w: header FileVersion %s conflicts with CSV column layout %s", ErrMalformedCSV, header.FileVersion, detectedVer)
	}

	wantCols := len(cols)
	sf := &StockFile{
		Header: header,
		Stocks: make([]Stock, 0, max(0, len(lines)-1)),
	}

	for rowIdx := 1; rowIdx < len(lines); rowIdx++ {
		line := lines[rowIdx]
		if strings.TrimSpace(line) == "" {
			return nil, fmt.Errorf("%w: blank line at line %d", ErrMalformedCSV, rowIdx+1)
		}
		fields := strings.Split(line, ";")
		if len(fields) != wantCols {
			return nil, fmt.Errorf("%w: line %d has %d columns, want %d (avoid ';' inside product fields)", ErrMalformedCSV, rowIdx+1, len(fields), wantCols)
		}
		qty, err := csvDecimalToCanonical(fields[4])
		if err != nil {
			return nil, fmt.Errorf("%w: line %d ClosingStockQuantity: %v", ErrMalformedCSV, rowIdx+1, err)
		}
		item := Stock{
			ProductCategory:      strings.TrimSpace(fields[0]),
			ProductCode:          fields[1],
			ProductDescription:   fields[2],
			ProductNumberCode:    fields[3],
			ClosingStockQuantity: qty,
			UnitOfMeasure:        fields[5],
		}
		if wantCols == 7 {
			val, err := csvDecimalToCanonical(fields[6])
			if err != nil {
				return nil, fmt.Errorf("%w: line %d ClosingStockValue: %v", ErrMalformedCSV, rowIdx+1, err)
			}
			item.ClosingStockValue = val
		}
		sf.Stocks = append(sf.Stocks, item)
	}

	return sf, nil
}

// WriteCSV validates sf with Check and writes an AT-compliant UTF-8 CSV file using ';'
// field separators and ',' decimal separators (Portaria n.º 2/2015 & 126/2019 Art. 5.º).
// Nothing is written if validation fails or if any text field contains ';', CR, or LF.
func WriteCSV(w io.Writer, sf *StockFile) error {
	if probs := Check(sf); len(probs) > 0 {
		return probs
	}
	if sf.Header.NoStock {
		return Problems{{Field: "header.noStock", Message: "CSV format lists products; use XML (or the Portal das Finanças no-stock option) when header.noStock is true"}}
	}

	var buf bytes.Buffer
	if sf.Header.FileVersion == Version201 {
		buf.WriteString(strings.Join(csvHeader201, ";"))
	} else {
		buf.WriteString(strings.Join(csvHeader102, ";"))
	}
	buf.WriteString("\r\n")

	for i, st := range sf.Stocks {
		for _, pair := range []struct{ name, val string }{
			{"productCategory", st.ProductCategory},
			{"productCode", st.ProductCode},
			{"productDescription", st.ProductDescription},
			{"productNumberCode", st.ProductNumberCode},
			{"unitOfMeasure", st.UnitOfMeasure},
		} {
			if strings.ContainsAny(pair.val, ";\r\n") {
				return Problems{{
					Field:   fmt.Sprintf("stocks[%d].%s", i, pair.name),
					Message: "contains ';', CR, or LF, which cannot be represented in AT CSV format (use XML instead)",
				}}
			}
		}
		if sf.Header.FileVersion == Version102 && st.ClosingStockValue != "" {
			return Problems{{
				Field:   fmt.Sprintf("stocks[%d].closingStockValue", i),
				Message: "version 1_02 CSV has 6 columns and cannot represent ClosingStockValue without data loss (use XML or version 2_01)",
			}}
		}
		buf.WriteString(st.ProductCategory)
		buf.WriteByte(';')
		buf.WriteString(st.ProductCode)
		buf.WriteByte(';')
		buf.WriteString(st.ProductDescription)
		buf.WriteByte(';')
		buf.WriteString(st.ProductNumberCode)
		buf.WriteByte(';')
		buf.WriteString(strings.ReplaceAll(st.ClosingStockQuantity, ".", ","))
		buf.WriteByte(';')
		buf.WriteString(st.UnitOfMeasure)
		if sf.Header.FileVersion == Version201 {
			buf.WriteByte(';')
			buf.WriteString(strings.ReplaceAll(st.ClosingStockValue, ".", ","))
		}
		buf.WriteString("\r\n")
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func equalCols(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func csvDecimalToCanonical(raw string) (string, error) {
	s := trimXMLSpace(raw)
	if s == "" {
		return "", fmt.Errorf("is empty")
	}
	if strings.ContainsRune(s, '.') {
		return "", fmt.Errorf("CSV must use ',' as decimal separator, not '.' (Portaria Art. 5.º n.º 1 d))")
	}
	if strings.Count(s, ",") > 1 {
		return "", fmt.Errorf("invalid decimal number")
	}
	canonical := strings.Replace(s, ",", ".", 1)
	if err := checkDecimal(canonical, true, -1); err != nil {
		return "", err
	}
	return canonical, nil
}
