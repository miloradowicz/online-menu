package names

import (
	"os"
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestCodesAreTheAPIs checks that the codes here are exactly the API's FieldErrorCode values, so
// handlers can pass them on as they are.
func TestCodesAreTheAPIs(t *testing.T) {
	raw, err := os.ReadFile("../../../api/admin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var def struct {
		Components struct {
			Schemas struct {
				FieldErrorCode struct {
					OneOf []struct {
						Const string `yaml:"const"`
					} `yaml:"oneOf"`
				} `yaml:"FieldErrorCode"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &def); err != nil {
		t.Fatal(err)
	}
	var api []string
	for _, c := range def.Components.Schemas.FieldErrorCode.OneOf {
		api = append(api, c.Const)
	}
	ours := []string{string(Required), string(TooLong), string(InvalidCharacter)}
	slices.Sort(api)
	slices.Sort(ours)
	if !slices.Equal(api, ours) {
		t.Errorf("the API's FieldErrorCode is %q, this package's codes %q", api, ours)
	}
}
