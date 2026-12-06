package themes

import "testing"

func TestInspectMockDataTypedMaps(t *testing.T) {
	type item struct{ Name string }
	data := map[string]any{
		"Policies": map[string]string{"shipping": "Ships in 2 days.", "returns": ""},
		"Items":    map[string]item{"a": {Name: "A"}},
		"Counts":   map[string]int{"x": 1},
		"Any":      map[string]any{"k": "v"},
	}
	fields := InspectMockData(data) // must not panic
	byName := map[string]FieldSchema{}
	for _, f := range fields {
		byName[f.Name] = f
	}
	pol := byName["Policies"]
	if pol.Type != "map[string]string" || len(pol.Children) != 2 {
		t.Fatalf("Policies = %+v", pol)
	}
	for _, c := range pol.Children {
		if c.Type != "string" {
			t.Errorf("Policies.%s type = %q, want string", c.Name, c.Type)
		}
	}
	items := byName["Items"]
	if len(items.Children) != 1 || items.Children[0].Type != "themes.item" || len(items.Children[0].Children) != 1 {
		t.Errorf("Items = %+v", items)
	}
	if c := byName["Counts"].Children; len(c) != 1 || c[0].Type != "int" {
		t.Errorf("Counts = %+v", c)
	}
	if c := byName["Any"].Children; len(c) != 1 || c[0].Type != "string" {
		t.Errorf("Any = %+v", c)
	}
}
