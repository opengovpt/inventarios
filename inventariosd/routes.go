package main

import (
	"bytes"
	"context"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/opengovpt/inventarios"
)

type csvHeaderIn struct {
	FileVersion           string `json:"fileVersion,omitempty" doc:"Optional AT schema version (1_02 or 2_01); inferred from CSV columns if omitted."`
	TaxRegistrationNumber string `json:"taxRegistrationNumber,omitempty" doc:"9-digit Portuguese taxpayer NIF/NIPC."`
	FiscalYear            int    `json:"fiscalYear,omitempty" doc:"4-digit fiscal year (e.g. 2026)."`
	EndDate               string `json:"endDate,omitempty" doc:"Inventory closing date (YYYY-MM-DD)."`
	NoStock               bool   `json:"noStock,omitempty" doc:"True only when declaring zero stock."`
}

func (h *csvHeaderIn) toHeader() inventarios.StockHeader {
	if h == nil {
		return inventarios.StockHeader{}
	}
	return inventarios.StockHeader{
		FileVersion:           h.FileVersion,
		TaxRegistrationNumber: h.TaxRegistrationNumber,
		FiscalYear:            h.FiscalYear,
		EndDate:               h.EndDate,
		NoStock:               h.NoStock,
	}
}

type stockTextIn struct {
	Body struct {
		XML    string       `json:"xml,omitempty" doc:"AT Comunicação de Inventários XML document (v1_02 or v2_01). Provide xml or csv."`
		CSV    string       `json:"csv,omitempty" doc:"AT Comunicação de Inventários CSV text (';' separator, ',' decimal). Provide xml or csv."`
		Header *csvHeaderIn `json:"header,omitempty" doc:"Header metadata (taxRegistrationNumber, fiscalYear, endDate, optional fileVersion) used when parsing CSV."`
	}
}

func decodeStockTextIn(in *stockTextIn) (*inventarios.StockFile, string, error) {
	hasXML := strings.TrimSpace(in.Body.XML) != ""
	hasCSV := strings.TrimSpace(in.Body.CSV) != ""
	if hasXML == hasCSV {
		return nil, "", huma.Error400BadRequest("provide exactly one of xml or csv")
	}
	if hasXML {
		sf, err := inventarios.ReadXMLMax(strings.NewReader(in.Body.XML), maxBody)
		return sf, "xml", err
	}
	sf, err := inventarios.ReadCSVMax(strings.NewReader(in.Body.CSV), in.Body.Header.toHeader(), maxBody)
	return sf, "csv", err
}

func (s *service) registerRoutes() {
	refTags := []string{"Reference"}
	invTags := []string{"Inventarios"}

	type categoriesOut struct {
		Body struct {
			Categories []inventarios.CategoryInfo `json:"categories" doc:"Official AT ProductCategory codes (M, P, A, S, T, B)."`
		}
	}
	add(s, huma.Operation{
		OperationID: "list-categories",
		Method:      http.MethodGet,
		Path:        "/v1/categories",
		Tags:        refTags,
		Summary:     "List official AT inventory ProductCategory codes",
		Description: "Returns all official Portaria n.º 2/2015 and Portaria n.º 126/2019 ProductCategory codes (M, P, A, S, T, B).",
	}, func(ctx context.Context, _ *struct{}) (*categoriesOut, error) {
		out := &categoriesOut{}
		out.Body.Categories = append([]inventarios.CategoryInfo(nil), inventarios.Categories...)
		return out, nil
	})

	type nifIn struct {
		Body struct {
			NIF string `json:"nif" doc:"9-digit Portuguese NIF/NIPC to validate."`
		}
	}
	type nifOut struct {
		Body struct {
			Valid bool `json:"valid"`
		}
	}
	add(s, huma.Operation{
		OperationID: "validate-nif",
		Method:      http.MethodPost,
		Path:        "/v1/inventarios/validate-nif",
		Tags:        refTags,
		Summary:     "Validate a Portuguese NIF/NIPC check digit",
		Description: "Checks whether a 9-digit Portuguese NIF/NIPC satisfies AT prefix and mod-11 check-digit rules.",
	}, func(ctx context.Context, in *nifIn) (*nifOut, error) {
		out := &nifOut{}
		out.Body.Valid = inventarios.ValidateNIF(in.Body.NIF)
		return out, nil
	})

	type validateOut struct {
		Body struct {
			Valid        bool                  `json:"valid"`
			Format       string                `json:"format"`
			ProblemCount int                   `json:"problemCount"`
			Truncated    bool                  `json:"truncated,omitempty"`
			Problems     []inventarios.Problem `json:"problems"`
			Summary      inventarios.Summary   `json:"summary"`
		}
	}
	add(s, huma.Operation{
		OperationID: "validate",
		Method:      http.MethodPost,
		Path:        "/v1/inventarios/validate",
		Tags:        invTags,
		Summary:     "Validate an AT inventory XML or CSV file",
		Description: "Parses an AT Comunicação de Inventários XML or CSV document and validates every field against Portaria n.º 2/2015 (1_02) or Portaria n.º 126/2019 (2_01) XSD and statutory rules.",
	}, func(ctx context.Context, in *stockTextIn) (*validateOut, error) {
		sf, fmtName, err := decodeStockTextIn(in)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		probs, total := inventarios.CheckLimit(sf, inventarios.DefaultMaxProblems)
		if probs == nil {
			probs = []inventarios.Problem{}
		}
		out := &validateOut{}
		out.Body.Valid = total == 0
		out.Body.Format = fmtName
		out.Body.ProblemCount = total
		out.Body.Truncated = total > len(probs)
		out.Body.Problems = probs
		out.Body.Summary = inventarios.SummarizeWithValid(sf, total == 0)
		return out, nil
	})

	type summarizeOut struct {
		Body inventarios.Summary
	}
	add(s, huma.Operation{
		OperationID: "summarize",
		Method:      http.MethodPost,
		Path:        "/v1/inventarios/summarize",
		Tags:        invTags,
		Summary:     "Summarize an AT inventory XML or CSV file",
		Description: "Computes exact rational-arithmetic counts, quantities by unit, and closing stock values by ProductCategory.",
	}, func(ctx context.Context, in *stockTextIn) (*summarizeOut, error) {
		sf, _, err := decodeStockTextIn(in)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return &summarizeOut{Body: inventarios.Summarize(sf)}, nil
	})

	type parseOut struct {
		Body inventarios.StockFile
	}
	add(s, huma.Operation{
		OperationID: "parse",
		Method:      http.MethodPost,
		Path:        "/v1/inventarios/parse",
		Tags:        invTags,
		Summary:     "Parse an AT inventory XML or CSV file to JSON",
		Description: "Decodes an AT Comunicação de Inventários XML or CSV file into its typed JSON StockFile structure.",
	}, func(ctx context.Context, in *stockTextIn) (*parseOut, error) {
		sf, _, err := decodeStockTextIn(in)
		if err != nil {
			return nil, err
		}
		if sf.Stocks == nil {
			sf.Stocks = []inventarios.Stock{}
		}
		return &parseOut{Body: *sf}, nil
	})

	type buildIn struct {
		Body struct {
			Header struct {
				FileVersion           string `json:"fileVersion" doc:"AT schema version: 1_02 or 2_01."`
				TaxRegistrationNumber string `json:"taxRegistrationNumber" doc:"9-digit Portuguese NIF/NIPC."`
				FiscalYear            int    `json:"fiscalYear" doc:"4-digit fiscal year (2000-9999)."`
				EndDate               string `json:"endDate" doc:"Inventory closing date (YYYY-MM-DD)."`
				NoStock               bool   `json:"noStock,omitempty" doc:"Set true when declaring zero stock (stocks must be empty)."`
			} `json:"header"`
			Stocks []inventarios.Stock `json:"stocks,omitempty" doc:"Stock items (required unless header.noStock is true)."`
		}
	}
	toStockFile := func(in *buildIn) *inventarios.StockFile {
		return &inventarios.StockFile{
			Header: inventarios.StockHeader{
				FileVersion:           in.Body.Header.FileVersion,
				TaxRegistrationNumber: in.Body.Header.TaxRegistrationNumber,
				FiscalYear:            in.Body.Header.FiscalYear,
				EndDate:               in.Body.Header.EndDate,
				NoStock:               in.Body.Header.NoStock,
			},
			Stocks: in.Body.Stocks,
		}
	}
	type xmlOut struct {
		Body struct {
			XML string `json:"xml" doc:"Validated AT Comunicação de Inventários XML document."`
		}
	}
	add(s, huma.Operation{
		OperationID: "build-xml",
		Method:      http.MethodPost,
		Path:        "/v1/inventarios/build-xml",
		Tags:        invTags,
		Summary:     "Build a validated AT inventory XML file from JSON",
		Description: "Validates a structured StockFile and renders schema-compliant AT XML (1_02 or 2_01).",
	}, func(ctx context.Context, in *buildIn) (*xmlOut, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		if err := inventarios.WriteXML(&buf, toStockFile(in)); err != nil {
			return nil, err
		}
		out := &xmlOut{}
		out.Body.XML = buf.String()
		return out, nil
	})

	type csvOut struct {
		Body struct {
			CSV string `json:"csv" doc:"Validated AT Comunicação de Inventários CSV text (';' separator, ',' decimal)."`
		}
	}
	add(s, huma.Operation{
		OperationID: "build-csv",
		Method:      http.MethodPost,
		Path:        "/v1/inventarios/build-csv",
		Tags:        invTags,
		Summary:     "Build a validated AT inventory CSV file from JSON",
		Description: "Validates a structured StockFile and renders Portaria-compliant AT CSV (';' field separator, ',' decimal separator).",
	}, func(ctx context.Context, in *buildIn) (*csvOut, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		if err := inventarios.WriteCSV(&buf, toStockFile(in)); err != nil {
			return nil, err
		}
		out := &csvOut{}
		out.Body.CSV = buf.String()
		return out, nil
	})

	type convertIn struct {
		Body struct {
			XML    string       `json:"xml,omitempty" doc:"Source AT XML document. Provide xml or csv."`
			CSV    string       `json:"csv,omitempty" doc:"Source AT CSV text. Provide xml or csv."`
			Header *csvHeaderIn `json:"header,omitempty" doc:"Header metadata required when converting CSV to XML."`
			To     string       `json:"to" enum:"xml,csv" doc:"Target format: xml or csv."`
		}
	}
	type convertOut struct {
		Body struct {
			Format  string              `json:"format"`
			Content string              `json:"content"`
			Summary inventarios.Summary `json:"summary"`
		}
	}
	add(s, huma.Operation{
		OperationID: "convert",
		Method:      http.MethodPost,
		Path:        "/v1/inventarios/convert",
		Tags:        invTags,
		Summary:     "Convert an AT inventory file between XML and CSV",
		Description: "Parses, validates, and converts an AT Comunicação de Inventários document between XML and CSV formats.",
	}, func(ctx context.Context, in *convertIn) (*convertOut, error) {
		st := &stockTextIn{}
		st.Body.XML = in.Body.XML
		st.Body.CSV = in.Body.CSV
		st.Body.Header = in.Body.Header
		sf, _, err := decodeStockTextIn(st)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		switch in.Body.To {
		case "xml":
			err = inventarios.WriteXML(&buf, sf)
		case "csv":
			err = inventarios.WriteCSV(&buf, sf)
		default:
			return nil, huma.Error400BadRequest("to must be xml or csv")
		}
		if err != nil {
			return nil, err
		}
		out := &convertOut{}
		out.Body.Format = in.Body.To
		out.Body.Content = buf.String()
		out.Body.Summary = inventarios.SummarizeWithValid(sf, true)
		return out, nil
	})
}
