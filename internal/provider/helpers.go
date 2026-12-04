package provider

import (
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cargoforge/terraform-provider-cargoforge/internal/client"
)

// clientFrom pulls the API client out of provider data handed to Configure.
func clientFrom(data any, diags *diag.Diagnostics) *client.Client {
	if data == nil {
		// The provider isn't configured yet (validation runs before Configure).
		return nil
	}
	c, ok := data.(*client.Client)
	if !ok {
		diags.AddError("Unexpected provider data", fmt.Sprintf("Expected *client.Client, got %T.", data))
		return nil
	}
	return c
}

func stringPtrOrNull(s *string) types.String {
	if s == nil {
		return types.StringNull()
	}
	return types.StringValue(*s)
}

func optString(v types.String) *string {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	s := v.ValueString()
	return &s
}

// splitID splits an import ID of the form "a/b".
func splitID(id string, want int, format string) ([]string, error) {
	parts := strings.Split(id, "/")
	if len(parts) != want {
		return nil, fmt.Errorf("expected an import ID like %q, got %q", format, id)
	}
	for _, p := range parts {
		if p == "" {
			return nil, fmt.Errorf("expected an import ID like %q, got %q", format, id)
		}
	}
	return parts, nil
}
