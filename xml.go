package inventarios

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

const xmlSchemaInstanceNS = "http://www.w3.org/2001/XMLSchema-instance"

// trimXMLSpace strips only W3C XML 1.0 ASCII whitespace (#x20, #x9, #xD, #xA),
// matching XSD whiteSpace="collapse" without stripping Unicode spaces like NBSP.
func trimXMLSpace(s string) string {
	return strings.Trim(s, " \t\r\n")
}

func isAllXMLSpace(b []byte) bool {
	for _, c := range b {
		if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			return false
		}
	}
	return true
}

const maxXMLTagBytes = 64 << 10

func hasForbiddenAttrs(attrs []xml.Attr, allowXSI bool) bool {
	var seen map[xml.Name]struct{}
	if len(attrs) > 1 {
		seen = make(map[xml.Name]struct{}, len(attrs))
	}
	for _, a := range attrs {
		if seen != nil {
			if _, dup := seen[a.Name]; dup {
				return true
			}
			seen[a.Name] = struct{}{}
		}
		if a.Name.Space == "" && a.Name.Local == "xmlns" {
			if a.Value == "http://www.w3.org/2000/xmlns/" || a.Value == "http://www.w3.org/XML/1998/namespace" {
				return true
			}
			continue
		}
		if a.Name.Space == "xmlns" {
			// Reject illegal XML Namespaces 1.0 bindings:
			// - empty URI, literal "xmlns", or reserved xmlns URI
			// - non-NCName prefix (e.g. xmlns:1, xmlns:-, xmlns:a:b)
			// - redeclaring reserved prefix "xmlns"
			// - binding "xml" to any URI other than http://www.w3.org/XML/1998/namespace
			//   or binding another prefix to http://www.w3.org/XML/1998/namespace
			if a.Value == "" || a.Value == "xmlns" || a.Value == "http://www.w3.org/2000/xmlns/" ||
				!isValidXMLNCName(a.Name.Local) ||
				a.Name.Local == "xmlns" ||
				(a.Name.Local == "xml") != (a.Value == "http://www.w3.org/XML/1998/namespace") {
				return true
			}
			continue
		}
		if allowXSI && a.Name.Space == xmlSchemaInstanceNS &&
			(a.Name.Local == "schemaLocation" || a.Name.Local == "noNamespaceSchemaLocation") {
			continue
		}
		return true
	}
	return false
}

func isXMLNCNameStart(r rune) bool {
	if r < 0x80 {
		return (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '_'
	}
	return (r >= 0xC0 && r <= 0xD6) || (r >= 0xD8 && r <= 0xF6) ||
		(r >= 0xF8 && r <= 0x2FF) || (r >= 0x370 && r <= 0x37D) ||
		(r >= 0x37F && r <= 0x1FFF) || (r >= 0x200C && r <= 0x200D) ||
		(r >= 0x2070 && r <= 0x218F) || (r >= 0x2C00 && r <= 0x2FEF) ||
		(r >= 0x3001 && r <= 0xD7FF) || (r >= 0xF900 && r <= 0xFDCF) ||
		(r >= 0xFDF0 && r <= 0xFFFD) || (r >= 0x10000 && r <= 0xEFFFF)
}

func isXMLNCNameChar(r rune) bool {
	if isXMLNCNameStart(r) {
		return true
	}
	if r < 0x80 {
		return (r >= '0' && r <= '9') || r == '-' || r == '.'
	}
	return r == 0xB7 || (r >= 0x0300 && r <= 0x036F) || (r >= 0x203F && r <= 0x2040)
}

func isValidXMLNCName(s string) bool {
	if s == "" {
		return false
	}
	r, sz := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError || !isXMLNCNameStart(r) {
		return false
	}
	for i := sz; i < len(s); {
		r, sz = utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError || !isXMLNCNameChar(r) {
			return false
		}
		i += sz
	}
	return true
}

func validateRawPI(pi []byte, atDocStart bool) error {
	if err := checkXML10Runes(pi); err != nil {
		return err
	}
	if len(pi) == 0 {
		return fmt.Errorf("%w: empty processing instruction target", ErrMalformedXML)
	}
	r, sz := utf8.DecodeRune(pi)
	if !isXMLNCNameStart(r) {
		return fmt.Errorf("%w: invalid processing instruction target", ErrMalformedXML)
	}
	k := sz
	for k < len(pi) {
		r, sz = utf8.DecodeRune(pi[k:])
		if !isXMLNCNameChar(r) {
			break
		}
		k += sz
	}
	if k < len(pi) && !isXMLSpaceByte(pi[k]) {
		return fmt.Errorf("%w: missing whitespace after processing instruction target", ErrMalformedXML)
	}
	if !atDocStart && bytes.EqualFold(pi[:k], []byte("xml")) {
		return fmt.Errorf("%w: XML declaration is only allowed at the start of the document", ErrMalformedXML)
	}
	return nil
}

func checkXML10Runes(chunk []byte) error {
	for i := 0; i < len(chunk); {
		c := chunk[i]
		if c < 0x80 {
			if !isValidXML10Rune(rune(c)) {
				return fmt.Errorf("%w: forbidden XML 1.0 control character", ErrMalformedXML)
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRune(chunk[i:])
		if r == utf8.RuneError && sz == 1 {
			return fmt.Errorf("%w: invalid UTF-8 byte sequence", ErrMalformedXML)
		}
		if !isValidXML10Rune(r) {
			return fmt.Errorf("%w: forbidden XML 1.0 character", ErrMalformedXML)
		}
		i += sz
	}
	return nil
}

func parseXML10CharRef(b []byte, i int) (int, error) {
	n := len(b)
	j := i + 2
	base := 10
	if j < n && b[j] == 'x' {
		base = 16
		j++
	}
	startNum := j
	var val uint64
	overflow := false
	for j < n && b[j] != ';' {
		ch := b[j]
		var d uint64
		switch {
		case ch >= '0' && ch <= '9':
			d = uint64(ch - '0')
		case base == 16 && ch >= 'a' && ch <= 'f':
			d = uint64(ch-'a') + 10
		case base == 16 && ch >= 'A' && ch <= 'F':
			d = uint64(ch-'A') + 10
		default:
			return 0, fmt.Errorf("%w: invalid numeric character reference", ErrMalformedXML)
		}
		if val <= 0x10FFFF {
			val = val*uint64(base) + d
			if val > 0x10FFFF {
				overflow = true
			}
		}
		j++
	}
	if j >= n || b[j] != ';' || j == startNum || overflow || !isValidXML10Rune(rune(val)) {
		return 0, fmt.Errorf("%w: forbidden XML 1.0 numeric character reference", ErrMalformedXML)
	}
	return j + 1, nil
}

// checkXML10Raw enforces XML 1.0 well-formedness rules that Go's encoding/xml relaxes
// in a single O(N) pass: (1) no raw invalid XML 1.0 runes anywhere (including inside
// comments, CDATA sections, and processing instructions), (2) no numeric character
// references to surrogates (&#xD800;..&#xDFFF;) or forbidden XML 1.0 code points
// (&#0;, &#xFFFE;, &#xFFFF;) which Go's decoder would silently convert to U+FFFD,
// (3) strict PI target/whitespace, no <! directives, mandatory inter-attribute
// whitespace, and (4) no oversized start tags (> 64 KiB).
func checkXML10Raw(b []byte) error {
	n := len(b)
	inTag := false
	tagIsClose := false
	tagStart := 0
	depth := 0
	var quote byte

	for i := 0; i < n; {
		if inTag {
			if i-tagStart > maxXMLTagBytes {
				return fmt.Errorf("%w: XML tag exceeds maximum length", ErrMalformedXML)
			}
			c := b[i]
			if c < 0x80 {
				if quote != 0 {
					if c == quote {
						quote = 0
						if i+1 < n {
							next := b[i+1]
							if next != '>' && next != '/' && !isXMLSpaceByte(next) {
								return fmt.Errorf("%w: missing whitespace between XML attributes", ErrMalformedXML)
							}
						}
						i++
						continue
					}
					if c == '<' {
						return fmt.Errorf("%w: unexpected '<' inside XML attribute value", ErrMalformedXML)
					}
					if c == '&' && i+2 < n && b[i+1] == '#' {
						next, err := parseXML10CharRef(b, i)
						if err != nil {
							return err
						}
						i = next
						if i-tagStart > maxXMLTagBytes {
							return fmt.Errorf("%w: XML tag exceeds maximum length", ErrMalformedXML)
						}
						continue
					}
					if !isValidXML10Rune(rune(c)) {
						return fmt.Errorf("%w: forbidden XML 1.0 control character", ErrMalformedXML)
					}
					i++
					continue
				}
				if c == '"' || c == '\'' {
					quote = c
					i++
					continue
				}
				if c == '>' {
					if tagIsClose {
						if depth > 0 {
							depth--
						}
					} else if !(i > tagStart+1 && b[i-1] == '/') {
						depth++
					}
					inTag = false
					tagIsClose = false
					i++
					continue
				}
				if c == '<' {
					return fmt.Errorf("%w: unexpected '<' inside XML tag", ErrMalformedXML)
				}
				if !isValidXML10Rune(rune(c)) {
					return fmt.Errorf("%w: forbidden XML 1.0 control character", ErrMalformedXML)
				}
				i++
				continue
			}
			r, sz := utf8.DecodeRune(b[i:])
			if r == utf8.RuneError && sz == 1 {
				return fmt.Errorf("%w: invalid UTF-8 byte sequence", ErrMalformedXML)
			}
			if !isValidXML10Rune(r) {
				return fmt.Errorf("%w: forbidden XML 1.0 character", ErrMalformedXML)
			}
			i += sz
			continue
		}

		c := b[i]
		if c < 0x80 {
			if c == '&' {
				if depth == 0 {
					return fmt.Errorf("%w: character or entity reference outside root element", ErrMalformedXML)
				}
				if i+2 < n && b[i+1] == '#' {
					next, err := parseXML10CharRef(b, i)
					if err != nil {
						return err
					}
					i = next
					continue
				}
			}
			if c == '<' {
				if i+2 <= n && b[i+1] == '?' {
					end := bytes.Index(b[i+2:], []byte("?>"))
					if end < 0 {
						return fmt.Errorf("%w: unterminated processing instruction", ErrMalformedXML)
					}
					if err := validateRawPI(b[i+2:i+2+end], i == 0); err != nil {
						return err
					}
					i += 2 + end + 2
					continue
				}
				if i+4 <= n && bytes.Equal(b[i:i+4], []byte("<!--")) {
					end := bytes.Index(b[i+4:], []byte("-->"))
					if end < 0 {
						return fmt.Errorf("%w: unterminated XML comment", ErrMalformedXML)
					}
					body := b[i+4 : i+4+end]
					if bytes.Contains(body, []byte("--")) || (len(body) > 0 && body[len(body)-1] == '-') {
						return fmt.Errorf("%w: '--' is forbidden inside XML comments", ErrMalformedXML)
					}
					if err := checkXML10Runes(body); err != nil {
						return err
					}
					i += 4 + end + 3
					continue
				}
				if i+9 <= n && bytes.Equal(b[i:i+9], []byte("<![CDATA[")) {
					if depth < 3 {
						return fmt.Errorf("%w: CDATA section is only allowed inside leaf text elements", ErrMalformedXML)
					}
					end := bytes.Index(b[i+9:], []byte("]]>"))
					if end < 0 {
						return fmt.Errorf("%w: unterminated CDATA section", ErrMalformedXML)
					}
					if err := checkXML10Runes(b[i+9 : i+9+end]); err != nil {
						return err
					}
					i += 9 + end + 3
					continue
				}
				if i+2 <= n && b[i+1] == '!' {
					return fmt.Errorf("%w: XML directives and DTD declarations are forbidden", ErrMalformedXML)
				}
				inTag = true
				tagIsClose = i+1 < n && b[i+1] == '/'
				tagStart = i
				quote = 0
				i++
				continue
			}
			if !isValidXML10Rune(rune(c)) {
				return fmt.Errorf("%w: forbidden XML 1.0 control character", ErrMalformedXML)
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && sz == 1 {
			return fmt.Errorf("%w: invalid UTF-8 byte sequence", ErrMalformedXML)
		}
		if !isValidXML10Rune(r) {
			return fmt.Errorf("%w: forbidden XML 1.0 character", ErrMalformedXML)
		}
		i += sz
	}
	return nil
}

// ReadXML parses an AT Comunicação de Inventários XML document (v1_02 or v2_01)
// up to DefaultMaxBytes (64 MiB). It supports UTF-8 (with optional BOM),
// Windows-1252, ISO-8859-1, and ISO-8859-15 declarations without external dependencies.
func ReadXML(r io.Reader) (*StockFile, error) {
	return ReadXMLMax(r, DefaultMaxBytes)
}

// ReadXMLMax parses an AT Comunicação de Inventários XML document with a custom byte cap.
func ReadXMLMax(r io.Reader, maxBytes int64) (*StockFile, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	limit := maxBytes + 1
	if maxBytes == math.MaxInt64 {
		limit = math.MaxInt64
	}
	raw, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformedXML, err)
	}
	if maxBytes < math.MaxInt64 && int64(len(raw)) > maxBytes {
		return nil, ErrTooLarge
	}
	utf8Bytes, err := decodeXMLCharset(raw)
	if err != nil {
		return nil, err
	}
	if err := checkXML10Raw(utf8Bytes); err != nil {
		return nil, err
	}

	dec := xml.NewDecoder(bytes.NewReader(utf8Bytes))
	dec.Strict = true
	dec.Entity = map[string]string{} // disable custom entity expansion

	var root xml.StartElement
	seenProlog := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil, fmt.Errorf("%w: empty XML document", ErrMalformedXML)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: invalid XML syntax", ErrMalformedXML)
		}
		switch t := tok.(type) {
		case xml.ProcInst:
			if strings.EqualFold(t.Target, "xml") && seenProlog {
				return nil, fmt.Errorf("%w: XML declaration is only allowed at the start of the document", ErrMalformedXML)
			}
			seenProlog = true
		case xml.Comment:
			seenProlog = true
		case xml.CharData:
			if !isAllXMLSpace(t) {
				return nil, fmt.Errorf("%w: unexpected text before root element", ErrMalformedXML)
			}
			seenProlog = true
		case xml.Directive:
			return nil, fmt.Errorf("%w: XML directives and DTD declarations are forbidden", ErrMalformedXML)
		case xml.StartElement:
			root = t
			goto parsedRoot
		}
	}

parsedRoot:
	if root.Name.Local != "StockFile" {
		return nil, fmt.Errorf("%w: root element must be StockFile", ErrMalformedXML)
	}
	if hasForbiddenAttrs(root.Attr, true) {
		return nil, fmt.Errorf("%w: unexpected attribute on StockFile", ErrMalformedXML)
	}
	expectedVer := ""
	switch root.Name.Space {
	case Namespace102:
		expectedVer = Version102
	case Namespace201:
		expectedVer = Version201
	default:
		return nil, fmt.Errorf("%w: root namespace must be %s or %s", ErrMalformedXML, Namespace102, Namespace201)
	}

	sf := &StockFile{Stocks: []Stock{}}
	seenHeader := false

	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: unexpected end of StockFile", ErrMalformedXML)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			goto afterRoot
		case xml.Comment:
			continue
		case xml.CharData:
			if !isAllXMLSpace(t) {
				return nil, fmt.Errorf("%w: unexpected character data inside StockFile", ErrMalformedXML)
			}
		case xml.Directive, xml.ProcInst:
			return nil, fmt.Errorf("%w: XML directives and processing instructions are forbidden inside StockFile", ErrMalformedXML)
		case xml.StartElement:
			if t.Name.Space != root.Name.Space {
				return nil, fmt.Errorf("%w: element namespace mismatch", ErrMalformedXML)
			}
			if hasForbiddenAttrs(t.Attr, true) {
				return nil, fmt.Errorf("%w: unexpected attribute on %s", ErrMalformedXML, t.Name.Local)
			}
			switch t.Name.Local {
			case "StockHeader":
				if seenHeader || len(sf.Stocks) > 0 {
					return nil, fmt.Errorf("%w: StockHeader must appear exactly once before Stock elements", ErrMalformedXML)
				}
				hdr, err := decodeStockHeader(dec, root.Name.Space)
				if err != nil {
					return nil, err
				}
				sf.Header = hdr
				seenHeader = true
			case "Stock":
				if !seenHeader {
					return nil, fmt.Errorf("%w: StockHeader must precede Stock elements", ErrMalformedXML)
				}
				st, err := decodeStockItem(dec, root.Name.Space)
				if err != nil {
					return nil, err
				}
				sf.Stocks = append(sf.Stocks, st)
			default:
				return nil, fmt.Errorf("%w: unexpected element inside StockFile", ErrMalformedXML)
			}
		}
	}

afterRoot:
	if !seenHeader {
		return nil, fmt.Errorf("%w: missing StockHeader", ErrMalformedXML)
	}
	if sf.Header.FileVersion != "" && sf.Header.FileVersion != expectedVer {
		return nil, fmt.Errorf("%w: StockHeader FileVersion does not match StockFile namespace", ErrMalformedXML)
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: trailing garbage after StockFile", ErrMalformedXML)
		}
		switch t := tok.(type) {
		case xml.Comment, xml.ProcInst:
			continue
		case xml.CharData:
			if !isAllXMLSpace(t) {
				return nil, fmt.Errorf("%w: trailing text after StockFile", ErrMalformedXML)
			}
		default:
			return nil, fmt.Errorf("%w: unexpected trailing XML content", ErrMalformedXML)
		}
	}
	return sf, nil
}

func decodeStockHeader(dec *xml.Decoder, ns string) (StockHeader, error) {
	var h StockHeader
	var seen [5]bool
	lastOrder := -1
	for {
		tok, err := dec.Token()
		if err != nil {
			return h, fmt.Errorf("%w: truncated StockHeader", ErrMalformedXML)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			for i, ok := range seen {
				if !ok {
					names := []string{"FileVersion", "TaxRegistrationNumber", "FiscalYear", "EndDate", "NoStock"}
					return h, fmt.Errorf("%w: missing StockHeader.%s", ErrMalformedXML, names[i])
				}
			}
			return h, nil
		case xml.Comment:
			continue
		case xml.CharData:
			if !isAllXMLSpace(t) {
				return h, fmt.Errorf("%w: unexpected text inside StockHeader", ErrMalformedXML)
			}
		case xml.Directive, xml.ProcInst:
			return h, fmt.Errorf("%w: XML directives and processing instructions are forbidden inside StockHeader", ErrMalformedXML)
		case xml.StartElement:
			if t.Name.Space != ns {
				return h, fmt.Errorf("%w: StockHeader child namespace mismatch", ErrMalformedXML)
			}
			if hasForbiddenAttrs(t.Attr, true) {
				return h, fmt.Errorf("%w: unexpected attribute on StockHeader child", ErrMalformedXML)
			}
			order := -1
			switch t.Name.Local {
			case "FileVersion":
				order = 0
			case "TaxRegistrationNumber":
				order = 1
			case "FiscalYear":
				order = 2
			case "EndDate":
				order = 3
			case "NoStock":
				order = 4
			default:
				return h, fmt.Errorf("%w: unexpected element inside StockHeader", ErrMalformedXML)
			}
			if seen[order] || order < lastOrder {
				return h, fmt.Errorf("%w: StockHeader element out of order or duplicated", ErrMalformedXML)
			}
			seen[order] = true
			lastOrder = order
			val, err := readLeafText(dec)
			if err != nil {
				return h, err
			}
			switch order {
			case 0:
				h.FileVersion = val
			case 1:
				h.TaxRegistrationNumber = trimXMLSpace(val)
			case 2:
				y, err := strconv.Atoi(trimXMLSpace(val))
				if err != nil {
					return h, fmt.Errorf("%w: FiscalYear must be an integer", ErrMalformedXML)
				}
				h.FiscalYear = y
			case 3:
				h.EndDate = trimXMLSpace(val)
			case 4:
				switch trimXMLSpace(val) {
				case "true", "1":
					h.NoStock = true
				case "false", "0":
					h.NoStock = false
				default:
					return h, fmt.Errorf("%w: NoStock must be true or false", ErrMalformedXML)
				}
			}
		}
	}
}

func decodeStockItem(dec *xml.Decoder, ns string) (Stock, error) {
	var st Stock
	var seen [7]bool
	lastOrder := -1
	for {
		tok, err := dec.Token()
		if err != nil {
			return st, fmt.Errorf("%w: truncated Stock element", ErrMalformedXML)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			reqCount := 6
			if ns == Namespace201 {
				reqCount = 7
			}
			for i := 0; i < reqCount; i++ {
				if !seen[i] {
					names := []string{
						"ProductCategory", "ProductCode", "ProductDescription",
						"ProductNumberCode", "ClosingStockQuantity", "UnitOfMeasure", "ClosingStockValue",
					}
					return st, fmt.Errorf("%w: missing Stock.%s", ErrMalformedXML, names[i])
				}
			}
			return st, nil
		case xml.Comment:
			continue
		case xml.CharData:
			if !isAllXMLSpace(t) {
				return st, fmt.Errorf("%w: unexpected text inside Stock", ErrMalformedXML)
			}
		case xml.Directive, xml.ProcInst:
			return st, fmt.Errorf("%w: XML directives and processing instructions are forbidden inside Stock", ErrMalformedXML)
		case xml.StartElement:
			if t.Name.Space != ns {
				return st, fmt.Errorf("%w: Stock child namespace mismatch", ErrMalformedXML)
			}
			if hasForbiddenAttrs(t.Attr, true) {
				return st, fmt.Errorf("%w: unexpected attribute on Stock child", ErrMalformedXML)
			}
			order := -1
			switch t.Name.Local {
			case "ProductCategory":
				order = 0
			case "ProductCode":
				order = 1
			case "ProductDescription":
				order = 2
			case "ProductNumberCode":
				order = 3
			case "ClosingStockQuantity":
				order = 4
			case "UnitOfMeasure":
				order = 5
			case "ClosingStockValue":
				order = 6
			default:
				return st, fmt.Errorf("%w: unexpected element inside Stock", ErrMalformedXML)
			}
			if seen[order] || order < lastOrder {
				return st, fmt.Errorf("%w: Stock element out of order or duplicated", ErrMalformedXML)
			}
			seen[order] = true
			lastOrder = order
			val, err := readLeafText(dec)
			if err != nil {
				return st, err
			}
			switch order {
			case 0:
				st.ProductCategory = val
			case 1:
				st.ProductCode = val
			case 2:
				st.ProductDescription = val
			case 3:
				st.ProductNumberCode = val
			case 4:
				st.ClosingStockQuantity = trimXMLSpace(val)
			case 5:
				st.UnitOfMeasure = val
			case 6:
				v := trimXMLSpace(val)
				if v == "" {
					return st, fmt.Errorf("%w: ClosingStockValue element is empty", ErrMalformedXML)
				}
				st.ClosingStockValue = v
			}
		}
	}
}

func readLeafText(dec *xml.Decoder) (string, error) {
	var b strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", fmt.Errorf("%w: unexpected EOF reading element text", ErrMalformedXML)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			return b.String(), nil
		case xml.CharData:
			b.Write(t)
		case xml.Comment:
			continue
		default:
			return "", fmt.Errorf("%w: unexpected nested XML inside leaf element", ErrMalformedXML)
		}
	}
}

// WriteXML validates sf with Check and writes an AT-compliant UTF-8 XML StockFile.
// If Check finds any problem, nothing is written and the Problems error is returned.
func WriteXML(w io.Writer, sf *StockFile) error {
	if probs := Check(sf); len(probs) > 0 {
		return probs
	}
	ns := Namespace201
	if sf.Header.FileVersion == Version102 {
		ns = Namespace102
	}
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	fmt.Fprintf(&buf, `<StockFile xmlns="%s">`+"\n", ns)
	buf.WriteString("  <StockHeader>\n")
	writeElem(&buf, "    ", "FileVersion", sf.Header.FileVersion)
	writeElem(&buf, "    ", "TaxRegistrationNumber", sf.Header.TaxRegistrationNumber)
	writeElem(&buf, "    ", "FiscalYear", strconv.Itoa(sf.Header.FiscalYear))
	writeElem(&buf, "    ", "EndDate", sf.Header.EndDate)
	writeElem(&buf, "    ", "NoStock", strconv.FormatBool(sf.Header.NoStock))
	buf.WriteString("  </StockHeader>\n")
	for _, st := range sf.Stocks {
		buf.WriteString("  <Stock>\n")
		writeElem(&buf, "    ", "ProductCategory", st.ProductCategory)
		writeElem(&buf, "    ", "ProductCode", st.ProductCode)
		writeElem(&buf, "    ", "ProductDescription", st.ProductDescription)
		writeElem(&buf, "    ", "ProductNumberCode", st.ProductNumberCode)
		writeElem(&buf, "    ", "ClosingStockQuantity", st.ClosingStockQuantity)
		writeElem(&buf, "    ", "UnitOfMeasure", st.UnitOfMeasure)
		if sf.Header.FileVersion == Version201 || st.ClosingStockValue != "" {
			writeElem(&buf, "    ", "ClosingStockValue", st.ClosingStockValue)
		}
		buf.WriteString("  </Stock>\n")
	}
	buf.WriteString("</StockFile>\n")
	_, err := w.Write(buf.Bytes())
	return err
}

func writeElem(buf *bytes.Buffer, indent, name, val string) {
	buf.WriteString(indent)
	buf.WriteByte('<')
	buf.WriteString(name)
	buf.WriteByte('>')
	_ = xml.EscapeText(buf, []byte(val))
	buf.WriteString("</")
	buf.WriteString(name)
	buf.WriteString(">\n")
}

func hasXMLDeclPrefix(b []byte) bool {
	if len(b) < 5 || !strings.EqualFold(string(b[:5]), "<?xml") {
		return false
	}
	if len(b) == 5 {
		return true
	}
	switch b[5] {
	case ' ', '\t', '\r', '\n', '?':
		return true
	}
	return false
}

func isXMLSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func isValidXMLEncName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		if i == 0 {
			if !isLetter {
				return false
			}
			continue
		}
		if !isLetter && !(c >= '0' && c <= '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// parseXMLDecl strictly validates an XML 1.0 XMLDecl at byte 0:
//
//	XMLDecl ::= '<?xml' VersionInfo EncodingDecl? SDDecl? S? '?>'
//
// and returns the encoding value and its exact byte span within raw.
func parseXMLDecl(raw []byte) (encoding string, valStart, valEnd int, hasDecl bool, err error) {
	if !hasXMLDeclPrefix(raw) {
		return "", 0, 0, false, nil
	}
	if !bytes.HasPrefix(raw, []byte("<?xml")) {
		return "", 0, 0, true, fmt.Errorf("%w: XML declaration must begin with lowercase \"<?xml\"", ErrMalformedXML)
	}
	limit := min(len(raw), maxXMLTagBytes)
	end := bytes.Index(raw[:limit], []byte("?>"))
	if end < 0 {
		return "", 0, 0, true, fmt.Errorf("%w: unterminated XML declaration", ErrMalformedXML)
	}
	pos := 5
	skipWS := func() int {
		start := pos
		for pos < end && isXMLSpaceByte(raw[pos]) {
			pos++
		}
		return pos - start
	}
	readPseudoAttr := func(name string) (string, int, int, bool, error) {
		if !bytes.HasPrefix(raw[pos:end], []byte(name)) {
			return "", 0, 0, false, nil
		}
		pos += len(name)
		skipWS()
		if pos >= end || raw[pos] != '=' {
			return "", 0, 0, true, fmt.Errorf("%w: malformed %s in XML declaration", ErrMalformedXML, name)
		}
		pos++
		skipWS()
		if pos >= end || (raw[pos] != '"' && raw[pos] != '\'') {
			return "", 0, 0, true, fmt.Errorf("%w: unquoted %s in XML declaration", ErrMalformedXML, name)
		}
		q := raw[pos]
		pos++
		vs := pos
		for pos < end && raw[pos] != q {
			pos++
		}
		if pos >= end {
			return "", 0, 0, true, fmt.Errorf("%w: unterminated %s in XML declaration", ErrMalformedXML, name)
		}
		ve := pos
		pos++
		return string(raw[vs:ve]), vs, ve, true, nil
	}

	if skipWS() == 0 {
		return "", 0, 0, true, fmt.Errorf("%w: XML declaration requires whitespace before version", ErrMalformedXML)
	}
	ver, _, _, ok, err := readPseudoAttr("version")
	if err != nil {
		return "", 0, 0, true, err
	}
	if !ok || ver != "1.0" {
		return "", 0, 0, true, fmt.Errorf("%w: XML declaration must start with version=\"1.0\"", ErrMalformedXML)
	}

	ws := skipWS()
	if pos < end && ws > 0 && bytes.HasPrefix(raw[pos:end], []byte("encoding")) {
		enc, vs, ve, _, err := readPseudoAttr("encoding")
		if err != nil {
			return "", 0, 0, true, err
		}
		if !isValidXMLEncName(enc) {
			return "", 0, 0, true, fmt.Errorf("%w: invalid XML encoding name", ErrMalformedXML)
		}
		encoding, valStart, valEnd = enc, vs, ve
		ws = skipWS()
	}
	if pos < end && ws > 0 && bytes.HasPrefix(raw[pos:end], []byte("standalone")) {
		sd, _, _, _, err := readPseudoAttr("standalone")
		if err != nil {
			return "", 0, 0, true, err
		}
		if sd != "yes" && sd != "no" {
			return "", 0, 0, true, fmt.Errorf("%w: standalone in XML declaration must be \"yes\" or \"no\"", ErrMalformedXML)
		}
		skipWS()
	}
	if pos != end {
		return "", 0, 0, true, fmt.Errorf("%w: malformed XML declaration", ErrMalformedXML)
	}
	return encoding, valStart, valEnd, true, nil
}

// decodeXMLCharset validates or transcodes XML bytes declared as UTF-8, Windows-1252,
// ISO-8859-1, or ISO-8859-15 into strict UTF-8 and normalizes the XML declaration.
func decodeXMLCharset(raw []byte) ([]byte, error) {
	hasUTF8BOM := bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	// XML 1.0: <?xml ...?> declaration is ONLY allowed at byte 0 (after optional BOM), never after whitespace.
	if len(raw) > 0 && !hasXMLDeclPrefix(raw) {
		trimmed := bytes.TrimLeft(raw, " \t\r\n")
		if hasXMLDeclPrefix(trimmed) {
			return nil, fmt.Errorf("%w: XML declaration is only allowed at the start of the document", ErrMalformedXML)
		}
	}
	enc, valStart, valEnd, _, err := parseXMLDecl(raw)
	if err != nil {
		return nil, err
	}
	norm := strings.ToLower(enc)
	if hasUTF8BOM && norm != "" && norm != "utf-8" && norm != "utf8" {
		return nil, fmt.Errorf("%w: UTF-8 BOM conflicts with declared XML encoding", ErrMalformedXML)
	}
	switch norm {
	case "", "utf-8":
		if !utf8.Valid(raw) {
			return nil, fmt.Errorf("%w: invalid UTF-8 byte sequence", ErrMalformedXML)
		}
		return raw, nil
	case "utf8":
		if !utf8.Valid(raw) {
			return nil, fmt.Errorf("%w: invalid UTF-8 byte sequence", ErrMalformedXML)
		}
		return spliceEncodingUTF8(raw, valStart, valEnd), nil
	case "windows-1252", "cp1252":
		utf8Out, err := decodeSingleByte(raw, cp1252Table)
		if err != nil {
			return nil, err
		}
		return spliceEncodingUTF8(utf8Out, valStart, valEnd), nil
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1":
		utf8Out := decodeLatin1(raw)
		return spliceEncodingUTF8(utf8Out, valStart, valEnd), nil
	case "iso-8859-15", "iso8859-15", "latin9", "latin-9":
		utf8Out := decodeLatin9(raw)
		return spliceEncodingUTF8(utf8Out, valStart, valEnd), nil
	default:
		return nil, fmt.Errorf("%w: unsupported XML character encoding", ErrMalformedXML)
	}
}

// spliceEncodingUTF8 replaces only the ASCII encoding value span [valStart:valEnd]
// inside an already-validated XML declaration (all bytes up to valEnd are pure ASCII,
// so single-byte transcoding preserves byte offsets identically).
func spliceEncodingUTF8(utf8Bytes []byte, valStart, valEnd int) []byte {
	if valStart <= 0 || valEnd < valStart || valEnd > len(utf8Bytes) {
		return utf8Bytes
	}
	var out bytes.Buffer
	out.Grow(len(utf8Bytes) + 8)
	out.Write(utf8Bytes[:valStart])
	out.WriteString("UTF-8")
	out.Write(utf8Bytes[valEnd:])
	return out.Bytes()
}

var cp1252Table = [128]rune{
	0x20AC, -1, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021,
	0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, -1, 0x017D, -1,
	-1, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, -1, 0x017E, 0x0178,
	0x00A0, 0x00A1, 0x00A2, 0x00A3, 0x00A4, 0x00A5, 0x00A6, 0x00A7,
	0x00A8, 0x00A9, 0x00AA, 0x00AB, 0x00AC, 0x00AD, 0x00AE, 0x00AF,
	0x00B0, 0x00B1, 0x00B2, 0x00B3, 0x00B4, 0x00B5, 0x00B6, 0x00B7,
	0x00B8, 0x00B9, 0x00BA, 0x00BB, 0x00BC, 0x00BD, 0x00BE, 0x00BF,
	0x00C0, 0x00C1, 0x00C2, 0x00C3, 0x00C4, 0x00C5, 0x00C6, 0x00C7,
	0x00C8, 0x00C9, 0x00CA, 0x00CB, 0x00CC, 0x00CD, 0x00CE, 0x00CF,
	0x00D0, 0x00D1, 0x00D2, 0x00D3, 0x00D4, 0x00D5, 0x00D6, 0x00D7,
	0x00D8, 0x00D9, 0x00DA, 0x00DB, 0x00DC, 0x00DD, 0x00DE, 0x00DF,
	0x00E0, 0x00E1, 0x00E2, 0x00E3, 0x00E4, 0x00E5, 0x00E6, 0x00E7,
	0x00E8, 0x00E9, 0x00EA, 0x00EB, 0x00EC, 0x00ED, 0x00EE, 0x00EF,
	0x00F0, 0x00F1, 0x00F2, 0x00F3, 0x00F4, 0x00F5, 0x00F6, 0x00F7,
	0x00F8, 0x00F9, 0x00FA, 0x00FB, 0x00FC, 0x00FD, 0x00FE, 0x00FF,
}

func decodeSingleByte(raw []byte, high [128]rune) ([]byte, error) {
	var out bytes.Buffer
	out.Grow(len(raw) + len(raw)/8)
	for _, b := range raw {
		if b < 0x80 {
			out.WriteByte(b)
			continue
		}
		r := high[b-0x80]
		if r < 0 {
			return nil, fmt.Errorf("%w: invalid Windows-1252 byte", ErrMalformedXML)
		}
		out.WriteRune(r)
	}
	return out.Bytes(), nil
}

func decodeLatin1(raw []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(raw) + len(raw)/8)
	for _, b := range raw {
		out.WriteRune(rune(b))
	}
	return out.Bytes()
}

func decodeLatin9(raw []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(raw) + len(raw)/8)
	for _, b := range raw {
		var r rune
		switch b {
		case 0xA4:
			r = 0x20AC // €
		case 0xA6:
			r = 0x0160 // Š
		case 0xA8:
			r = 0x0161 // š
		case 0xB4:
			r = 0x017D // Ž
		case 0xB8:
			r = 0x017E // ž
		case 0xBC:
			r = 0x0152 // Œ
		case 0xBD:
			r = 0x0153 // œ
		case 0xBE:
			r = 0x0178 // Ÿ
		default:
			r = rune(b)
		}
		out.WriteRune(r)
	}
	return out.Bytes()
}
