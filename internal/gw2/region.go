package gw2

import (
	"fmt"
	"strings"
)

// Region is a World vs. World region, as the API spells it in paths and keys.
type Region string

const (
	NA Region = "na"
	EU Region = "eu"
)

// ParseRegion reads a region setting, "na" or "eu" in any case.
func ParseRegion(s string) (Region, error) {
	switch r := Region(strings.ToLower(s)); r {
	case NA, EU:
		return r, nil
	}
	return "", fmt.Errorf("unknown WvW region %q (want na or eu)", s)
}

// Name is the region's name, such as "Europe".
func (r Region) Name() string {
	if r == EU {
		return "Europe"
	}
	return "North America"
}

// Adjective is the region's name as an adjective, such as "European".
func (r Region) Adjective() string {
	if r == EU {
		return "European"
	}
	return "North American"
}

// matchPrefix is the region's number in match ids.
func (r Region) matchPrefix() int {
	if r == EU {
		return 2
	}
	return 1
}
