package model

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"time"
)

var (
	timeType    = reflect.TypeFor[time.Time]()
	stringType  = reflect.TypeFor[string]()
	boolType    = reflect.TypeFor[bool]()
	intType     = reflect.TypeFor[int]()
	int8Type    = reflect.TypeFor[int8]()
	int16Type   = reflect.TypeFor[int16]()
	int32Type   = reflect.TypeFor[int32]()
	int64Type   = reflect.TypeFor[int64]()
	uintType    = reflect.TypeFor[uint]()
	uint8Type   = reflect.TypeFor[uint8]()
	uint16Type  = reflect.TypeFor[uint16]()
	uint32Type  = reflect.TypeFor[uint32]()
	uint64Type  = reflect.TypeFor[uint64]()
	float32Type = reflect.TypeFor[float32]()
	float64Type = reflect.TypeFor[float64]()
)

func parseBoolRaw(raw string) (bool, error) {
	switch raw {
	case "", "false", "0":
		return false, nil
	case "true", "1", "on":
		return true, nil
	default:
		return false, fmt.Errorf("invalid boolean")
	}
}

func compileParser(typ reflect.Type) func(string) (any, error) {
	switch typ {
	case stringType:
		return func(raw string) (any, error) { return raw, nil }
	case boolType:
		return func(raw string) (any, error) { return parseBoolRaw(raw) }
	case intType:
		return func(raw string) (any, error) {
			if raw == "" {
				return int(0), nil
			}
			n, err := strconv.ParseInt(raw, 10, strconv.IntSize)
			return int(n), err
		}
	case int8Type:
		return func(raw string) (any, error) {
			if raw == "" {
				return int8(0), nil
			}
			n, err := strconv.ParseInt(raw, 10, 8)
			return int8(n), err
		}
	case int16Type:
		return func(raw string) (any, error) {
			if raw == "" {
				return int16(0), nil
			}
			n, err := strconv.ParseInt(raw, 10, 16)
			return int16(n), err
		}
	case int32Type:
		return func(raw string) (any, error) {
			if raw == "" {
				return int32(0), nil
			}
			n, err := strconv.ParseInt(raw, 10, 32)
			return int32(n), err
		}
	case int64Type:
		return func(raw string) (any, error) {
			if raw == "" {
				return int64(0), nil
			}
			return strconv.ParseInt(raw, 10, 64)
		}
	case uintType:
		return func(raw string) (any, error) {
			if raw == "" {
				return uint(0), nil
			}
			n, err := strconv.ParseUint(raw, 10, strconv.IntSize)
			return uint(n), err
		}
	case uint8Type:
		return func(raw string) (any, error) {
			if raw == "" {
				return uint8(0), nil
			}
			n, err := strconv.ParseUint(raw, 10, 8)
			return uint8(n), err
		}
	case uint16Type:
		return func(raw string) (any, error) {
			if raw == "" {
				return uint16(0), nil
			}
			n, err := strconv.ParseUint(raw, 10, 16)
			return uint16(n), err
		}
	case uint32Type:
		return func(raw string) (any, error) {
			if raw == "" {
				return uint32(0), nil
			}
			n, err := strconv.ParseUint(raw, 10, 32)
			return uint32(n), err
		}
	case uint64Type:
		return func(raw string) (any, error) {
			if raw == "" {
				return uint64(0), nil
			}
			return strconv.ParseUint(raw, 10, 64)
		}
	case float32Type:
		return func(raw string) (any, error) {
			if raw == "" {
				return float32(0), nil
			}
			n, err := strconv.ParseFloat(raw, 32)
			if err == nil && (math.IsNaN(n) || math.IsInf(n, 0)) {
				err = fmt.Errorf("non-finite number")
			}
			return float32(n), err
		}
	case float64Type:
		return func(raw string) (any, error) {
			if raw == "" {
				return float64(0), nil
			}
			n, err := strconv.ParseFloat(raw, 64)
			if err == nil && (math.IsNaN(n) || math.IsInf(n, 0)) {
				err = fmt.Errorf("non-finite number")
			}
			return n, err
		}
	case timeType:
		return func(raw string) (any, error) {
			v, err := time.Parse(time.RFC3339Nano, raw)
			return v.UTC(), err
		}
	}
	return func(raw string) (any, error) { return parse(raw, typ) }
}

func supported(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		return t.Elem().Kind() != reflect.Pointer && supported(t.Elem())
	}
	if t == timeType {
		return true
	}
	switch t.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return true
	}
	return false
}
func parse(raw string, typ reflect.Type) (any, error) {
	if typ.Kind() == reflect.Pointer {
		if raw == "" {
			return reflect.Zero(typ).Interface(), nil
		}
		value, err := parse(raw, typ.Elem())
		if err != nil {
			return nil, err
		}
		p := reflect.New(typ.Elem())
		p.Elem().Set(reflect.ValueOf(value))
		return p.Interface(), nil
	}
	if typ == timeType {
		v, err := time.Parse(time.RFC3339Nano, raw)
		return v.UTC(), err
	}
	v := reflect.New(typ).Elem()
	var err error
	switch typ.Kind() {
	case reflect.String:
		v.SetString(raw)
	case reflect.Bool:
		switch raw {
		case "", "false", "0":
			v.SetBool(false)
		case "true", "1", "on":
			v.SetBool(true)
		default:
			err = fmt.Errorf("invalid boolean")
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		var n int64
		if raw != "" {
			n, err = strconv.ParseInt(raw, 10, typ.Bits())
		}
		v.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		var n uint64
		if raw != "" {
			n, err = strconv.ParseUint(raw, 10, typ.Bits())
		}
		v.SetUint(n)
	case reflect.Float32, reflect.Float64:
		var n float64
		if raw != "" {
			n, err = strconv.ParseFloat(raw, typ.Bits())
		}
		if math.IsNaN(n) || math.IsInf(n, 0) {
			err = fmt.Errorf("non-finite number")
		}
		v.SetFloat(n)
	default:
		err = fmt.Errorf("unsupported field type")
	}
	return v.Interface(), err
}
