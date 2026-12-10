package api

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// flexibleString accepts a JSON string, number or boolean so device firmware
// variations (for example onekey sent as a bare number) are parsed without
// dropping the whole packet.
type flexibleString string

func (f *flexibleString) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if raw == "" || raw == "null" {
		*f = ""
		return nil
	}
	if raw[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		*f = flexibleString(value)
		return nil
	}
	*f = flexibleString(raw)
	return nil
}

// flexibleInt accepts both quoted and unquoted integral numbers.
type flexibleInt int

func (f *flexibleInt) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if raw == "" || raw == "null" {
		*f = 0
		return nil
	}
	if raw[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		raw = strings.TrimSpace(value)
		if raw == "" {
			*f = 0
			return nil
		}
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return fmt.Errorf("invalid integer %q", raw)
	}
	if math.IsNaN(value) || math.IsInf(value, 0) || value != math.Trunc(value) {
		return fmt.Errorf("invalid integer %q", raw)
	}
	if value < math.MinInt32 || value > math.MaxInt32 {
		return fmt.Errorf("integer %q out of range", raw)
	}
	*f = flexibleInt(int(value))
	return nil
}

// flexibleFloat accepts quoted and unquoted floating point values. An empty
// string or null becomes NaN, which the gateway treats as "not supplied".
type flexibleFloat float64

func (f *flexibleFloat) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if raw == "" || raw == "null" {
		*f = flexibleFloat(math.NaN())
		return nil
	}
	if raw[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		raw = strings.TrimSpace(value)
		if raw == "" {
			*f = flexibleFloat(math.NaN())
			return nil
		}
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return fmt.Errorf("invalid number %q", raw)
	}
	*f = flexibleFloat(value)
	return nil
}

func (f *flexibleFloat) value() *float64 {
	if f == nil {
		return nil
	}
	value := float64(*f)
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	return &value
}

func intValue(v *flexibleInt) int {
	if v == nil {
		return 0
	}
	return int(*v)
}
