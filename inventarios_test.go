package inventarios_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/opengovpt/inventarios"
)

func sampleValued() *inventarios.StockFile {
	return &inventarios.StockFile{
		Header: inventarios.StockHeader{
			FileVersion:           inventarios.Version201,
			TaxRegistrationNumber: "599999993",
			FiscalYear:            2026,
			EndDate:               "2026-12-31",
		},
		Stocks: []inventarios.Stock{
			{
				ProductCategory:      inventarios.CategoryMercadorias,
				ProductCode:          "P001",
				ProductDescription:   "Azeite Virgem Extra & Companhia",
				ProductNumberCode:    "5601234567890",
				ClosingStockQuantity: "10.5",
				UnitOfMeasure:        "L",
				ClosingStockValue:    "94.50",
			},
			{
				ProductCategory:      inventarios.CategoryAtivosBiologicos,
				ProductCode:          "B001",
				ProductDescription:   "Videiras jovens",
				ProductNumberCode:    "B001",
				ClosingStockQuantity: "20",
				UnitOfMeasure:        "UN",
				ClosingStockValue:    "400.00",
			},
		},
	}
}

func TestValidateNIF(t *testing.T) {
	for _, valid := range []string{"599999993", "501442600", "123456789", "999999990"} {
		if !inventarios.ValidateNIF(valid) {
			t.Errorf("ValidateNIF(%q) = false, want true", valid)
		}
	}
	for _, bad := range []string{"", "12345678", "1234567890", "000000000", "599999994", "401234567", "abcdefghi"} {
		if inventarios.ValidateNIF(bad) {
			t.Errorf("ValidateNIF(%q) = true, want false", bad)
		}
	}
}

func TestXMLAndCSVRoundTripAndCharsets(t *testing.T) {
	sf := sampleValued()
	var xmlBuf bytes.Buffer
	if err := inventarios.WriteXML(&xmlBuf, sf); err != nil {
		t.Fatalf("WriteXML: %v", err)
	}
	got, err := inventarios.ReadXML(bytes.NewReader(xmlBuf.Bytes()))
	if err != nil {
		t.Fatalf("ReadXML: %v", err)
	}
	if len(got.Stocks) != 2 || got.Stocks[0].ProductDescription != "Azeite Virgem Extra & Companhia" {
		t.Fatalf("round-trip mismatch: %+v", got)
	}

	// UTF-8 BOM accepted cleanly.
	bomXML := append([]byte{0xEF, 0xBB, 0xBF}, xmlBuf.Bytes()...)
	if _, err := inventarios.ReadXML(bytes.NewReader(bomXML)); err != nil {
		t.Fatalf("ReadXML with UTF-8 BOM: %v", err)
	}

	// Windows-1252 XML with Portuguese accents + € symbol preserved faithfully.
	win1252 := []byte("<?xml version=\"1.0\" encoding=\"Windows-1252\"?>\n" +
		"<StockFile xmlns=\"urn:StockFile:PT_2_01\">\n" +
		"<StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber>" +
		"<FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader>\n" +
		"<Stock><ProductCategory>M</ProductCategory><ProductCode>C1</ProductCode>" +
		"<ProductDescription>Ca\xe7arola 10\x80</ProductDescription><ProductNumberCode>C1</ProductNumberCode>" +
		"<ClosingStockQuantity>2</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure>" +
		"<ClosingStockValue>20.00</ClosingStockValue></Stock>\n</StockFile>\n")
	wgot, err := inventarios.ReadXML(bytes.NewReader(win1252))
	if err != nil {
		t.Fatalf("ReadXML Windows-1252: %v", err)
	}
	if wgot.Stocks[0].ProductDescription != "Caçarola 10€" {
		t.Fatalf("Windows-1252 description = %q, want %q", wgot.Stocks[0].ProductDescription, "Caçarola 10€")
	}

	// CSV round-trip (semicolon fields, comma decimals).
	var csvBuf bytes.Buffer
	if err := inventarios.WriteCSV(&csvBuf, sf); err != nil {
		t.Fatalf("WriteCSV: %v", err)
	}
	if !strings.Contains(csvBuf.String(), "10,5;L;94,50") {
		t.Fatalf("expected comma decimals in CSV, got:\n%s", csvBuf.String())
	}
	csvParsed, err := inventarios.ReadCSV(&csvBuf, inventarios.StockHeader{
		TaxRegistrationNumber: "599999993",
		FiscalYear:            2026,
		EndDate:               "2026-12-31",
	})
	if err != nil {
		t.Fatalf("ReadCSV: %v", err)
	}
	sum := inventarios.Summarize(csvParsed)
	if !sum.Valid || sum.TotalValue != "494.50" || sum.ItemCount != 2 || len(sum.ByCategory) != 2 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
}

func TestValidationAndSecurityDefenses(t *testing.T) {
	// 1. Version 1_02 rejects category B, accepts missing ClosingStockValue, rejects 3 decimal places on optional value.
	sf102 := &inventarios.StockFile{
		Header: inventarios.StockHeader{
			FileVersion:           inventarios.Version102,
			TaxRegistrationNumber: "599999993",
			FiscalYear:            2025,
			EndDate:               "2025-12-31",
		},
		Stocks: []inventarios.Stock{{
			ProductCategory:      inventarios.CategoryAtivosBiologicos,
			ProductCode:          "B1",
			ProductDescription:   "Bio",
			ProductNumberCode:    "B1",
			ClosingStockQuantity: "1",
			UnitOfMeasure:        "UN",
			ClosingStockValue:    "10.123",
		}},
	}
	probs := inventarios.Check(sf102)
	if len(probs) != 2 {
		t.Fatalf("expected 2 problems on 1_02 (category B + 3 decimals), got %v", probs)
	}

	// 2. Version 2_01 requires ClosingStockValue and rejects duplicate ProductCode & negative quantities.
	sf201 := sampleValued()
	sf201.Stocks[0].ClosingStockValue = ""
	sf201.Stocks[1].ProductCode = sf201.Stocks[0].ProductCode
	sf201.Stocks[1].ClosingStockQuantity = "-1"
	probs = inventarios.Check(sf201)
	if len(probs) != 3 {
		t.Fatalf("expected 3 problems on 2_01, got %v", probs)
	}

	// 3. NoStock consistency.
	noStock := &inventarios.StockFile{
		Header: inventarios.StockHeader{
			FileVersion:           inventarios.Version201,
			TaxRegistrationNumber: "599999993",
			FiscalYear:            2026,
			EndDate:               "2026-12-31",
			NoStock:               true,
		},
	}
	if p := inventarios.Check(noStock); len(p) != 0 {
		t.Fatalf("valid NoStock=true failed: %v", p)
	}
	var out bytes.Buffer
	if err := inventarios.WriteCSV(&out, noStock); err == nil {
		t.Fatal("WriteCSV should refuse NoStock=true")
	}

	// 4. XXE / DOCTYPE rejected, invalid UTF-8 rejected, ErrTooLarge enforced.
	xxe := `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><StockFile xmlns="urn:StockFile:PT_2_01"/>`
	if _, err := inventarios.ReadXML(strings.NewReader(xxe)); !errors.Is(err, inventarios.ErrMalformedXML) {
		t.Fatalf("expected ErrMalformedXML for DOCTYPE/XXE, got %v", err)
	}
	if _, err := inventarios.ReadXML(bytes.NewReader([]byte{0xFF, 0xFE})); !errors.Is(err, inventarios.ErrMalformedXML) {
		t.Fatalf("expected ErrMalformedXML for invalid UTF-8, got %v", err)
	}
	if _, err := inventarios.ReadXMLMax(strings.NewReader("<StockFile/>"), 5); !errors.Is(err, inventarios.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}

	// 5. CSV dot decimal rejected with clear Portaria error; semicolon in field refused by WriteCSV.
	badCSV := "ProductCategory;ProductCode;ProductDescription;ProductNumberCode;ClosingStockQuantity;UnitOfMeasure;ClosingStockValue\nM;P1;Item;P1;1.5;UN;10,00\n"
	if _, err := inventarios.ReadCSV(strings.NewReader(badCSV), inventarios.StockHeader{}); !errors.Is(err, inventarios.ErrMalformedCSV) {
		t.Fatalf("expected ErrMalformedCSV for dot decimal in CSV, got %v", err)
	}
	sfSemi := sampleValued()
	sfSemi.Stocks[0].ProductDescription = "Bad;Desc"
	if err := inventarios.WriteCSV(&out, sfSemi); err == nil {
		t.Fatal("WriteCSV should refuse semicolon inside ProductDescription")
	}
}

func TestAdversarialRegressions(t *testing.T) {
	// B1: Problem amplification capped at DefaultMaxProblems (1,000) while reporting exact total.
	big := &inventarios.StockFile{
		Header: inventarios.StockHeader{
			FileVersion:           inventarios.Version201,
			TaxRegistrationNumber: "599999993",
			FiscalYear:            2026,
			EndDate:               "2026-12-31",
		},
		Stocks: make([]inventarios.Stock, 500),
	}
	probs, total := inventarios.CheckLimit(big, inventarios.DefaultMaxProblems)
	if len(probs) != inventarios.DefaultMaxProblems {
		t.Fatalf("expected %d capped problems, got %d", inventarios.DefaultMaxProblems, len(probs))
	}
	if total <= inventarios.DefaultMaxProblems {
		t.Fatalf("expected total > %d, got %d", inventarios.DefaultMaxProblems, total)
	}
	if sum := inventarios.Summarize(big); sum.Valid {
		t.Fatal("Summarize should report Valid=false for invalid file")
	}

	// S1: Unicode whitespace (NBSP) is NOT stripped like ASCII whitespace, and unexpected attrs are rejected.
	nbspXML := `<?xml version="1.0" encoding="UTF-8"?>
<StockFile xmlns="urn:StockFile:PT_2_01">
  <StockHeader>
    <FileVersion>2_01</FileVersion>
    <TaxRegistrationNumber>` + "\u00A0599999993" + `</TaxRegistrationNumber>
    <FiscalYear>2026</FiscalYear>
    <EndDate>2026-12-31</EndDate>
    <NoStock>true</NoStock>
  </StockHeader>
</StockFile>`
	sfNBSP, err := inventarios.ReadXML(strings.NewReader(nbspXML))
	if err != nil {
		t.Fatalf("ReadXML NBSP: %v", err)
	}
	if len(inventarios.Check(sfNBSP)) == 0 {
		t.Fatal("Check must reject NBSP around NIF because XSD only collapses ASCII whitespace")
	}

	for name, xmlDoc := range map[string]string{
		"rootAttr":   `<StockFile xmlns="urn:StockFile:PT_2_01" bad="1"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`,
		"headerAttr": `<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader bad="1"><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`,
		"stockAttr":  `<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock bad="1"><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription>B</ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>1.00</ClosingStockValue></Stock></StockFile>`,
	} {
		if _, err := inventarios.ReadXML(strings.NewReader(xmlDoc)); !errors.Is(err, inventarios.ErrMalformedXML) {
			t.Fatalf("%s: expected ErrMalformedXML, got %v", name, err)
		}
	}

	// Redundant xmlns on child and encoding="utf8" are accepted.
	redundantNS := `<?xml version="1.0" encoding="utf8"?><StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader xmlns="urn:StockFile:PT_2_01"><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`
	sfRed, err := inventarios.ReadXML(strings.NewReader(redundantNS))
	if err != nil || len(inventarios.Check(sfRed)) != 0 {
		t.Fatalf("redundant xmlns + encoding=utf8 should succeed: sf=%+v err=%v", sfRed, err)
	}

	// S2: 1_02 XML with optional ClosingStockValue refuses lossy CSV conversion; trailing zero 10.120 accepted.
	sf102Val := &inventarios.StockFile{
		Header: inventarios.StockHeader{
			FileVersion:           inventarios.Version102,
			TaxRegistrationNumber: "599999993",
			FiscalYear:            2025,
			EndDate:               "2025-12-31",
		},
		Stocks: []inventarios.Stock{{
			ProductCategory:      inventarios.CategoryMercadorias,
			ProductCode:          "P1",
			ProductDescription:   "Item",
			ProductNumberCode:    "P1",
			ClosingStockQuantity: "2",
			UnitOfMeasure:        "UN",
			ClosingStockValue:    "10.120",
		}},
	}
	if p := inventarios.Check(sf102Val); len(p) != 0 {
		t.Fatalf("1_02 trailing zero 10.120 should be valid: %v", p)
	}
	var csvOut bytes.Buffer
	if err := inventarios.WriteCSV(&csvOut, sf102Val); err == nil {
		t.Fatal("WriteCSV must refuse silently dropping 1_02 ClosingStockValue")
	}

	// S2: U+FFFE and U+FFFF are rejected by Check (forbidden XML 1.0 chars).
	sfBadChar := sampleValued()
	sfBadChar.Stocks[0].ProductDescription = "Bad\uFFFEChar"
	if p := inventarios.Check(sfBadChar); len(p) == 0 {
		t.Fatal("Check must reject U+FFFE")
	}

	// MaxInt64 maxBytes must not overflow.
	if _, err := inventarios.ReadXMLMax(strings.NewReader(redundantNS), 1<<63-1); err != nil {
		t.Fatalf("ReadXMLMax(MaxInt64) failed: %v", err)
	}

	// Round 2 differential XSD cases:
	// - xmlns:p="xmlns" p:evil="1" on root, Stock, leaf
	// - xmlns:p="" p:xmlns="urn:x"
	// - empty/whitespace <ClosingStockValue/> in 1_02
	// - leading whitespace before <?xml
	// - surrogate numeric char refs &#xD800; / &#xD83D;&#xDE00;
	// - empty <Stock/> missing mandatory children (prevents memory amplification)
	badCases := map[string]string{
		"xmlns-spoof-root":   `<StockFile xmlns="urn:StockFile:PT_2_01" xmlns:p="xmlns" p:evil="1"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`,
		"xmlns-spoof-stock":  `<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock xmlns:p="xmlns" p:evil="1"><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription>B</ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>1.00</ClosingStockValue></Stock></StockFile>`,
		"xmlns-spoof-leaf":   `<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock><ProductCategory xmlns:p="xmlns" p:evil="1">M</ProductCategory><ProductCode>A</ProductCode><ProductDescription>B</ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>1.00</ClosingStockValue></Stock></StockFile>`,
		"xmlns-empty-prefix": `<StockFile xmlns="urn:StockFile:PT_2_01" xmlns:p="" p:xmlns="urn:x"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`,
		"empty-val-102":      `<StockFile xmlns="urn:StockFile:PT_1_02"><StockHeader><FileVersion>1_02</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2025</FiscalYear><EndDate>2025-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription>B</ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue/></Stock></StockFile>`,
		"ws-val-102":         `<StockFile xmlns="urn:StockFile:PT_1_02"><StockHeader><FileVersion>1_02</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2025</FiscalYear><EndDate>2025-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription>B</ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>   </ClosingStockValue></Stock></StockFile>`,
		"ws-before-decl":     " <?xml version=\"1.0\" encoding=\"UTF-8\"?><StockFile xmlns=\"urn:StockFile:PT_2_01\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>",
		"nl-before-decl":     "\n<?xml version=\"1.0\" encoding=\"UTF-8\"?><StockFile xmlns=\"urn:StockFile:PT_2_01\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>",
		"surrogate-d800":     `<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription>Bad&#xD800;Char</ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>1.00</ClosingStockValue></Stock></StockFile>`,
		"surrogate-pair":     `<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription>&#xD83D;&#xDE00;</ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>1.00</ClosingStockValue></Stock></StockFile>`,
		"empty-stock-elem":   `<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock/></StockFile>`,
	}
	for name, xmlDoc := range badCases {
		if _, err := inventarios.ReadXML(strings.NewReader(xmlDoc)); !errors.Is(err, inventarios.ErrMalformedXML) {
			t.Fatalf("%s: expected ErrMalformedXML, got %v", name, err)
		}
	}

	// CSV ProductCategory must not strip Unicode NBSP (only ASCII whitespace).
	nbspCSV := "ProductCategory;ProductCode;ProductDescription;ProductNumberCode;ClosingStockQuantity;UnitOfMeasure;ClosingStockValue\n\u00A0M;P1;Item;P1;1;UN;10,00\n"
	sfCSV, err := inventarios.ReadCSV(strings.NewReader(nbspCSV), inventarios.StockHeader{
		TaxRegistrationNumber: "599999993", FiscalYear: 2026, EndDate: "2026-12-31",
	})
	if err != nil {
		t.Fatalf("ReadCSV NBSP: %v", err)
	}
	if len(inventarios.Check(sfCSV)) == 0 {
		t.Fatal("Check must reject NBSP-prefixed ProductCategory in CSV")
	}
}

func TestRound3AdversarialXMLHardening(t *testing.T) {
	// R3-B2: 256 KiB run of '<' inside/before tags must run in O(N) (< 500 ms), never O(N*maxTagBytes).
	flood := "<StockFile xmlns=\"urn:StockFile:PT_2_01\">" + strings.Repeat(strings.Repeat("<", 60000)+">", 4) + "</StockFile>"
	start := time.Now()
	if _, err := inventarios.ReadXML(strings.NewReader(flood)); !errors.Is(err, inventarios.ErrMalformedXML) {
		t.Fatalf("expected ErrMalformedXML on <-flood, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("checkXML10Raw took %v on 240 KiB <-flood (possible quadratic regression)", elapsed)
	}

	// R3-B3 & R3-N1: forbidden runes inside comments/CDATA, malformed XML declarations,
	// and reserved xml/xmlns prefix bindings.
	badCases := map[string][]byte{
		"comment-nul":          []byte("<StockFile xmlns=\"urn:StockFile:PT_2_01\"><!-- bad\x00comment --><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>"),
		"comment-ctrl":         []byte("<StockFile xmlns=\"urn:StockFile:PT_2_01\"><!-- bad\x01comment --><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>"),
		"comment-fffe":         []byte("<StockFile xmlns=\"urn:StockFile:PT_2_01\"><!-- bad\uFFFEcomment --><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>"),
		"comment-double-dash":  []byte("<StockFile xmlns=\"urn:StockFile:PT_2_01\"><!-- a--b --><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>"),
		"cdata-fffe":           []byte("<StockFile xmlns=\"urn:StockFile:PT_2_01\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription><![CDATA[x\uFFFEy]]></ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>1.00</ClosingStockValue></Stock></StockFile>"),
		"decl-missing-version": []byte(`<?xml encoding="windows-1252"?><StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"decl-bogus-attr":      []byte(`<?xml version="1.0" encoding="windows-1252" bogus="1"?><StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"decl-wrong-order":     []byte(`<?xml version="1.0" standalone="yes" encoding="windows-1252"?><StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"decl-uppercase":       []byte(`<?XML version="1.0" encoding="UTF-8"?><StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"xmlns-rebind-xmlns":   []byte(`<StockFile xmlns="urn:StockFile:PT_2_01" xmlns:xmlns="urn:x"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"xmlns-rebind-xml":     []byte(`<StockFile xmlns="urn:StockFile:PT_2_01" xmlns:xml="urn:wrong"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"xmlns-steal-xml-uri":  []byte(`<StockFile xmlns="urn:StockFile:PT_2_01" xmlns:p="http://www.w3.org/XML/1998/namespace"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
	}
	for name, raw := range badCases {
		if _, err := inventarios.ReadXML(bytes.NewReader(raw)); !errors.Is(err, inventarios.ErrMalformedXML) {
			t.Fatalf("%s: expected ErrMalformedXML, got %v", name, err)
		}
	}

	// Valid Windows-1252 XML with standalone="yes" still decodes cleanly.
	validWin1252 := []byte("<?xml version=\"1.0\" encoding=\"Windows-1252\" standalone=\"yes\"?>\n<StockFile xmlns=\"urn:StockFile:PT_2_01\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription>Caf\xe9</ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>1.00</ClosingStockValue></Stock></StockFile>")
	sf, err := inventarios.ReadXML(bytes.NewReader(validWin1252))
	if err != nil {
		t.Fatalf("valid Windows-1252 with standalone failed: %v", err)
	}
	if len(sf.Stocks) != 1 || sf.Stocks[0].ProductDescription != "Café" {
		t.Fatalf("unexpected decoded stock: %+v", sf.Stocks)
	}
}

func TestRound4AdversarialXMLWellFormedness(t *testing.T) {
	// R4-B1 & R4-B2 & R4-N1: all must fail with ErrMalformedXML matching xmllint rc=4.
	hugeAttr := strings.Repeat("x", 70000)
	badCases := map[string][]byte{
		"enc-ws-win1252":   []byte(`<?xml version="1.0" encoding=" windows-1252 "?><StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"enc-ws-utf8":      []byte(`<?xml version="1.0" encoding=" utf8 "?><StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"bom-win1252":      []byte("\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"windows-1252\"?><StockFile xmlns=\"urn:StockFile:PT_2_01\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription>Caf\xe9</ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>1.00</ClosingStockValue></Stock></StockFile>"),
		"prolog-directive": []byte(`<!FOO><StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"dup-xmlns":        []byte(`<StockFile xmlns="urn:wrong" xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"dup-xmlns-prefix": []byte(`<StockFile xmlns="urn:StockFile:PT_2_01" xmlns:a="urn:1" xmlns:a="urn:2"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"no-ws-attrs":      []byte(`<StockFile xmlns="urn:StockFile:PT_2_01"xmlns:a="urn:1"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"no-ws-pi-target":  []byte(`<?pi"foo"?><StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"pi-quote-desync":  []byte(`<?p '?><StockFile xmlns:z='>' xmlns="urn:StockFile:PT_2_01" xmlns:big="` + hugeAttr + `"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"upper-hex-ref":    []byte(`<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription>&#X41;</ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>1.00</ClosingStockValue></Stock></StockFile>`),
		"body-directive":   []byte(`<StockFile xmlns="urn:StockFile:PT_2_01"><!ELEMENT StockFile ANY><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"dup-expanded-xsi": []byte(`<StockFile xmlns="urn:StockFile:PT_2_01" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsi2="http://www.w3.org/2001/XMLSchema-instance" xsi:noNamespaceSchemaLocation="a.xsd" xsi2:noNamespaceSchemaLocation="b.xsd"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"xmlns-digit":      []byte(`<StockFile xmlns="urn:StockFile:PT_2_01" xmlns:1="urn:x"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"xmlns-hyphen":     []byte(`<StockFile xmlns="urn:StockFile:PT_2_01" xmlns:-="urn:x"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"xmlns-dot":        []byte(`<StockFile xmlns="urn:StockFile:PT_2_01" xmlns:.="urn:x"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"xmlns-combining":  []byte("<StockFile xmlns=\"urn:StockFile:PT_2_01\" xmlns:\u0300=\"urn:x\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>"),
		"xmlns-multicolon": []byte(`<StockFile xmlns="urn:StockFile:PT_2_01" xmlns:a:b="urn:x"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"prolog-cdata":     []byte(`<![CDATA[]]><StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"epilog-cdata":     []byte(`<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile><![CDATA[]]>`),
		"prolog-charref":   []byte(`&#x20;<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"epilog-charref":   []byte(`<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>&#x20;`),
		"root-cdata":       []byte(`<StockFile xmlns="urn:StockFile:PT_2_01"><![CDATA[]]><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"header-cdata":     []byte(`<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><![CDATA[ ]]><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>`),
		"stock-cdata":      []byte(`<StockFile xmlns="urn:StockFile:PT_2_01"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock><![CDATA[]]><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription>B</ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>1.00</ClosingStockValue></Stock></StockFile>`),
	}
	for name, raw := range badCases {
		if _, err := inventarios.ReadXML(bytes.NewReader(raw)); !errors.Is(err, inventarios.ErrMalformedXML) {
			t.Fatalf("%s: expected ErrMalformedXML, got %v", name, err)
		}
	}

	// R4-B2, R4-N2, R5-B2, R5-N1: valid XML 1.0 PIs (including epilog PI), leaf CDATA, and >512B whitespace XMLDecl must pass!
	goodCases := map[string][]byte{
		"pi-lt":           []byte("<?pi a < b ?>\n<StockFile xmlns=\"urn:StockFile:PT_2_01\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>"),
		"pi-apostrophe":   []byte("<?note Don't forget?>\n<StockFile xmlns=\"urn:StockFile:PT_2_01\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile><!-- " + hugeAttr + " -->"),
		"decl-long-ws":    []byte("<?xml version=\"1.0\"" + strings.Repeat(" ", 600) + "encoding=\"UTF-8\"?>\n<StockFile xmlns=\"urn:StockFile:PT_2_01\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>"),
		"ws-before-style": []byte("\n<?xml-stylesheet type=\"text/xsl\" href=\"x.xsl\"?>\n<StockFile xmlns=\"urn:StockFile:PT_2_01\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile>"),
		"epilog-pi":       []byte("<StockFile xmlns=\"urn:StockFile:PT_2_01\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>true</NoStock></StockHeader></StockFile><?epilog ok?>"),
		"leaf-cdata":      []byte("<StockFile xmlns=\"urn:StockFile:PT_2_01\"><StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber><FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader><Stock><ProductCategory>M</ProductCategory><ProductCode>A</ProductCode><ProductDescription><![CDATA[A & B]]></ProductDescription><ProductNumberCode>C</ProductNumberCode><ClosingStockQuantity>1</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure><ClosingStockValue>1.00</ClosingStockValue></Stock></StockFile>"),
	}
	for name, raw := range goodCases {
		if _, err := inventarios.ReadXML(bytes.NewReader(raw)); err != nil {
			t.Fatalf("%s: expected valid XML, got %v", name, err)
		}
	}
}
