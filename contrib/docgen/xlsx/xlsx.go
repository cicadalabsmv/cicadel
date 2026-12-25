// Package xlsx writes plain-data Excel workbooks with
// github.com/xuri/excelize/v2.
//
// Each sheet is one header row followed by data rows, without decorative
// styling. Pass product codes as strings to preserve leading zeros and
// plus signs. Strings are always stored as text, even when they look like
// numbers or formulas.
//
// Cell values may be strings (or any named string type), integers, floats,
// bools, time.Time (written as an Excel date with the built-in date-time
// format), time.Duration, []byte (as text), nil (an empty cell) or a pointer
// to one of these. Anything else is written as text with fmt.Sprint.
package xlsx

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/xuri/excelize/v2"
)

// ContentType is the media type of a .xlsx file.
const ContentType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

// Sheet is one worksheet: a header row followed by data rows.
type Sheet struct {
	Name   string // 1 to 31 characters, without : \ / ? * [ ]
	Header []string
	Rows   [][]any
}

// Write writes a workbook with sheets, in order, to w.
func Write(w io.Writer, sheets ...Sheet) error {
	if len(sheets) == 0 {
		return errors.New("xlsx: no sheets")
	}
	f := excelize.NewFile()
	defer f.Close()
	first := f.GetSheetName(0)
	for i, s := range sheets {
		var err error
		if i == 0 {
			err = f.SetSheetName(first, s.Name)
			if idx, _ := f.GetSheetIndex(s.Name); err == nil && idx != 0 {
				err = fmt.Errorf("invalid sheet name %q", s.Name)
			}
		} else {
			var idx int
			idx, err = f.NewSheet(s.Name)
			if err == nil && idx != i {
				err = fmt.Errorf("duplicate sheet name %q", s.Name)
			}
		}
		if err != nil {
			return fmt.Errorf("xlsx: sheet %q: %w", s.Name, err)
		}
		if err := writeSheet(f, s); err != nil {
			return fmt.Errorf("xlsx: sheet %q: %w", s.Name, err)
		}
	}
	return f.Write(w)
}

func writeSheet(f *excelize.File, s Sheet) error {
	sw, err := f.NewStreamWriter(s.Name)
	if err != nil {
		return err
	}
	row := 1
	if len(s.Header) > 0 {
		values := make([]any, len(s.Header))
		for i, h := range s.Header {
			values[i] = h
		}
		if err := sw.SetRow("A1", values); err != nil {
			return err
		}
		row++
	}
	for _, r := range s.Rows {
		values := make([]any, len(r))
		for i, v := range r {
			values[i] = cell(v)
		}
		ref, err := excelize.CoordinatesToCellName(1, row)
		if err != nil {
			return err
		}
		if err := sw.SetRow(ref, values); err != nil {
			return err
		}
		row++
	}
	return sw.Flush()
}

// cell normalizes v to a value excelize writes with the intended type.
func cell(v any) any {
	switch v := v.(type) {
	case nil, string, []byte, bool, time.Time, time.Duration,
		int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return v
	case fmt.Stringer:
		return v.String()
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			return nil
		}
		return cell(rv.Elem().Interface())
	case reflect.String:
		return rv.String()
	case reflect.Bool:
		return rv.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return rv.Uint()
	case reflect.Float32, reflect.Float64:
		return rv.Float()
	}
	return fmt.Sprint(v)
}

// Serve writes the workbook as a download named filename, with the .xlsx
// content type. The workbook is built in memory before anything is sent, so
// an error leaves the response untouched for the caller to report. Range and
// conditional requests work as with response.File.
func Serve(w http.ResponseWriter, r *http.Request, filename string, sheets ...Sheet) error {
	var b bytes.Buffer
	if err := Write(&b, sheets...); err != nil {
		return err
	}
	w.Header().Set("Content-Type", ContentType)
	response.File(w, r, filename, time.Time{}, bytes.NewReader(b.Bytes()))
	return nil
}
