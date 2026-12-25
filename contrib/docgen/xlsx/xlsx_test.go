package xlsx

import (
	"bytes"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

type code string

type status int

func (s status) String() string { return [...]string{"draft", "paid"}[s] }

func TestWriteKeepsTextAndTypes(t *testing.T) {
	name := "Example Co"
	var none *string
	when := time.Date(2026, 11, 15, 9, 30, 0, 0, time.UTC)
	var b bytes.Buffer
	err := Write(&b,
		Sheet{Name: "Customers", Header: []string{"Name", "Code", "Reference", "Visits", "Balance", "Active", "Joined", "Note", "Status"},
			Rows: [][]any{
				{&name, code("+00123"), "A000123", 3, 12.5, true, when, "=1+1", status(1)},
				{"Sample Co", "0077", nil, int64(0), float32(1), false, nil, none, nil},
			}},
		Sheet{Name: "Empty"},
	)
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(&b)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := f.GetSheetList(); len(got) != 2 || got[0] != "Customers" || got[1] != "Empty" {
		t.Fatalf("sheets %v", got)
	}
	rows, err := f.GetRows("Customers")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0][1] != "Code" || rows[1][0] != "Example Co" || rows[1][1] != "+00123" ||
		rows[1][2] != "A000123" || rows[1][7] != "=1+1" || rows[1][8] != "paid" || rows[2][1] != "0077" {
		t.Fatalf("rows %q", rows)
	}
	for cell, want := range map[string]excelize.CellType{
		"B2": excelize.CellTypeInlineString, "B3": excelize.CellTypeInlineString, "H2": excelize.CellTypeInlineString,
		"D2": excelize.CellTypeUnset, "F2": excelize.CellTypeBool,
	} {
		got, err := f.GetCellType("Customers", cell)
		if err != nil {
			t.Fatal(err)
		}
		if got != want && !(want == excelize.CellTypeInlineString && got == excelize.CellTypeSharedString) {
			t.Fatalf("%s type %v, want %v", cell, got, want)
		}
	}
	if v, _ := f.GetCellValue("Customers", "D2", excelize.Options{RawCellValue: true}); v != "3" {
		t.Fatalf("number %q", v)
	}
	if formula, _ := f.GetCellFormula("Customers", "H2"); formula != "" {
		t.Fatalf("text became formula %q", formula)
	}
	if v, _ := f.GetCellValue("Customers", "G2"); v == "" {
		t.Fatal("date missing")
	}
}

func TestWriteErrors(t *testing.T) {
	for _, sheets := range [][]Sheet{
		nil,
		{{Name: ""}},
		{{Name: "a/b"}},
		{{Name: "Same"}, {Name: "Same"}},
		{{Name: "This name is far longer than thirty one characters"}},
	} {
		if err := Write(new(bytes.Buffer), sheets...); err == nil {
			t.Fatalf("accepted %v", sheets)
		}
	}
}

func TestServe(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/export", nil)
	if err := Serve(w, r, "../report ޖ.xlsx", Sheet{Name: "Data", Header: []string{"A"}, Rows: [][]any{{"1"}}}); err != nil {
		t.Fatal(err)
	}
	h := w.Header()
	if w.Code != 200 || h.Get("Content-Type") != ContentType || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Content-Disposition") != `attachment; filename="report _.xlsx"; filename*=UTF-8''report%20%DE%96.xlsx` {
		t.Fatalf("%d %v", w.Code, h)
	}
	if _, err := excelize.OpenReader(w.Body); err != nil {
		t.Fatal(err)
	}

	w = httptest.NewRecorder()
	if err := Serve(w, r, "x.xlsx"); err == nil || w.Code != 200 || w.Body.Len() != 0 || len(w.Header()) != 0 {
		t.Fatal("failed export must leave the response untouched")
	}
}
