package difc

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewLabeledResource(t *testing.T) {
	r := NewLabeledResource("labeled-resource")

	require.NotNil(t, r)
	assert.Equal(t, "labeled-resource", r.Description)
	assert.True(t, r.Secrecy.Label.IsEmpty(), "NewLabeledResource should have empty secrecy label")
	assert.True(t, r.Integrity.Label.IsEmpty(), "NewLabeledResource should have empty integrity label")
	assert.Nil(t, r.Structure, "NewLabeledResource should have nil Structure")
}

func TestSimpleLabeledData_Overall(t *testing.T) {
	t.Run("returns the labels set on the data", func(t *testing.T) {
		assert := assert.New(t)

		labels := NewLabeledResource("simple-data")
		labels.Secrecy.Label.Add("private")
		labels.Integrity.Label.Add("trusted")

		data := &SimpleLabeledData{
			Data:   "some data",
			Labels: labels,
		}

		result := data.Overall()

		assert.Equal(labels, result)
		assert.True(result.Secrecy.Label.Contains("private"), "Expected secrecy tag to be present")
		assert.True(result.Integrity.Label.Contains("trusted"), "Expected integrity tag to be present")
	})

	t.Run("returns nil labels when not set", func(t *testing.T) {
		data := &SimpleLabeledData{
			Data:   42,
			Labels: nil,
		}

		result := data.Overall()
		assert.Nil(t, result)
	})
}

func TestSimpleLabeledData_ToResult(t *testing.T) {
	tests := []struct {
		name string
		data interface{}
	}{
		{name: "string data", data: "hello world"},
		{name: "integer data", data: 42},
		{name: "nil data", data: nil},
		{name: "map data", data: map[string]interface{}{"key": "value"}},
		{name: "slice data", data: []string{"a", "b", "c"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			labels := NewLabeledResource("test")
			sld := &SimpleLabeledData{
				Data:   tt.data,
				Labels: labels,
			}

			result, err := sld.ToResult()

			require.NoError(t, err, "ToResult should not return an error")
			assert.Equal(t, tt.data, result, "ToResult should return the data unchanged")
		})
	}
}

func TestCollectionLabeledData_Overall_EmptyCollection(t *testing.T) {
	c := &CollectionLabeledData{
		Items: []LabeledItem{},
	}

	result := c.Overall()

	require.NotNil(t, result)
	assert.Equal(t, "empty collection", result.Description)
	assert.True(t, result.Secrecy.Label.IsEmpty(), "Empty collection should have empty secrecy")
	assert.True(t, result.Integrity.Label.IsEmpty(), "Empty collection should have empty integrity")
}

func TestCollectionLabeledData_Overall_WithItems(t *testing.T) {
	tests := []struct {
		name            string
		items           []LabeledItem
		expectSecrecy   []Tag
		expectIntegrity []Tag
	}{
		{
			name: "single item with labels",
			items: []LabeledItem{
				{
					Data: "item1",
					Labels: &LabeledResource{
						Description: "item",
						Secrecy:     *NewSecrecyLabel([]Tag{"private"}...),
						Integrity:   *NewIntegrityLabel([]Tag{"trusted"}...),
					},
				},
			},
			expectSecrecy:   []Tag{"private"},
			expectIntegrity: []Tag{"trusted"},
		},
		{
			name: "disjoint integrity labels have empty intersection",
			items: []LabeledItem{
				{
					Data: "item1",
					Labels: &LabeledResource{
						Description: "item1",
						Secrecy:     *NewSecrecyLabel([]Tag{"tag1"}...),
						Integrity:   *NewIntegrityLabel([]Tag{"int1"}...),
					},
				},
				{
					Data: "item2",
					Labels: &LabeledResource{
						Description: "item2",
						Secrecy:     *NewSecrecyLabel([]Tag{"tag2"}...),
						Integrity:   *NewIntegrityLabel([]Tag{"int2"}...),
					},
				},
			},
			expectSecrecy:   []Tag{"tag1", "tag2"},
			expectIntegrity: []Tag{},
		},
		{
			name: "only integrity tags shared by every item survive",
			items: []LabeledItem{
				{Labels: &LabeledResource{
					Secrecy:   *NewSecrecyLabel("tag1"),
					Integrity: *NewIntegrityLabel("shared", "int1", "pair"),
				}},
				{Labels: &LabeledResource{
					Secrecy:   *NewSecrecyLabel("tag2"),
					Integrity: *NewIntegrityLabel("shared", "int2", "pair"),
				}},
				{Labels: &LabeledResource{
					Secrecy:   *NewSecrecyLabel("tag3"),
					Integrity: *NewIntegrityLabel("shared", "int3"),
				}},
			},
			expectSecrecy:   []Tag{"tag1", "tag2", "tag3"},
			expectIntegrity: []Tag{"shared"},
		},
		{
			name: "wildcard integrity followed by a specific tag",
			items: []LabeledItem{
				{Labels: &LabeledResource{Integrity: *NewIntegrityLabel(WildcardTag)}},
				{Labels: &LabeledResource{Integrity: *NewIntegrityLabel("approved")}},
			},
			expectSecrecy:   []Tag{},
			expectIntegrity: []Tag{"approved"},
		},
		{
			name: "specific integrity tag followed by wildcard",
			items: []LabeledItem{
				{Labels: &LabeledResource{Integrity: *NewIntegrityLabel("approved")}},
				{Labels: &LabeledResource{Integrity: *NewIntegrityLabel(WildcardTag)}},
			},
			expectSecrecy:   []Tag{},
			expectIntegrity: []Tag{"approved"},
		},
		{
			name: "empty integrity clears earlier tags and cannot be reseeded",
			items: []LabeledItem{
				{Labels: &LabeledResource{
					Secrecy:   *NewSecrecyLabel(),
					Integrity: *NewIntegrityLabel("trusted"),
				}},
				{Labels: NewLabeledResource("no integrity")},
				{Labels: &LabeledResource{
					Secrecy:   *NewSecrecyLabel(),
					Integrity: *NewIntegrityLabel("trusted"),
				}},
			},
			expectSecrecy:   []Tag{},
			expectIntegrity: []Tag{},
		},
		{
			name: "item with nil labels is skipped",
			items: []LabeledItem{
				{Data: "item1", Labels: nil},
				{
					Data: "item2",
					Labels: &LabeledResource{
						Description: "item2",
						Secrecy:     *NewSecrecyLabel([]Tag{"secret"}...),
						Integrity:   *NewIntegrityLabel("trusted"),
					},
				},
			},
			expectSecrecy:   []Tag{"secret"},
			expectIntegrity: []Tag{"trusted"},
		},
		{
			name: "all items with nil labels",
			items: []LabeledItem{
				{Data: "item1", Labels: nil},
				{Data: "item2", Labels: nil},
			},
			expectSecrecy:   []Tag{},
			expectIntegrity: []Tag{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)

			c := &CollectionLabeledData{Items: tt.items}
			result := c.Overall()

			require.NotNil(t, result)
			assert.Equal("collection", result.Description)

			assert.ElementsMatch(tt.expectSecrecy, result.Secrecy.Label.GetTags())
			assert.ElementsMatch(tt.expectIntegrity, result.Integrity.Label.GetTags())
			for _, item := range tt.items {
				if item.Labels != nil {
					assert.NotSame(item.Labels.Secrecy.Label, result.Secrecy.Label)
					assert.NotSame(item.Labels.Integrity.Label, result.Integrity.Label)
				}
			}
		})
	}
}

func TestCollectionLabeledData_ToResult(t *testing.T) {
	tests := []struct {
		name     string
		items    []LabeledItem
		wantLen  int
		wantData []interface{}
	}{
		{
			name:     "empty collection returns empty slice",
			items:    []LabeledItem{},
			wantLen:  0,
			wantData: []interface{}{},
		},
		{
			name: "single item",
			items: []LabeledItem{
				{Data: "hello", Labels: NewLabeledResource("item")},
			},
			wantLen:  1,
			wantData: []interface{}{"hello"},
		},
		{
			name: "multiple items returns all data",
			items: []LabeledItem{
				{Data: "first", Labels: NewLabeledResource("a")},
				{Data: 42, Labels: NewLabeledResource("b")},
				{Data: nil, Labels: NewLabeledResource("c")},
			},
			wantLen:  3,
			wantData: []interface{}{"first", 42, nil},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &CollectionLabeledData{Items: tt.items}

			result, err := c.ToResult()

			require.NoError(t, err)
			require.NotNil(t, result)

			resultSlice, ok := result.([]interface{})
			require.True(t, ok, "ToResult should return []interface{}")
			assert.Len(t, resultSlice, tt.wantLen)
			assert.Equal(t, tt.wantData, resultSlice)
		})
	}
}

func TestLabeledItemHelpers(t *testing.T) {
	items := []LabeledItem{
		{Data: "unlabeled"},
		{
			Data: "labeled",
			Labels: &LabeledResource{
				Secrecy:   *NewSecrecyLabel("private"),
				Integrity: *NewIntegrityLabel("trusted"),
			},
		},
	}

	overall := aggregateLabels(items, "empty", "collection")

	assert.Equal(t, "collection", overall.Description)
	assert.True(t, overall.Secrecy.Label.Contains("private"))
	assert.True(t, overall.Integrity.Label.Contains("trusted"))
	assert.Equal(t, []interface{}{"unlabeled", "labeled"}, itemsToResult(items))
	assert.Equal(t, "empty", aggregateLabels(nil, "empty", "collection").Description)
}

func TestFilteredCollectionLabeledData_Overall_EmptyAccessible(t *testing.T) {
	f := &FilteredCollectionLabeledData{
		Accessible: []LabeledItem{},
		Filtered: []FilteredItemDetail{
			{
				Item: LabeledItem{
					Data: "filtered-item",
					Labels: &LabeledResource{
						Description: "filtered",
						Secrecy:     *NewSecrecyLabel([]Tag{"secret"}...),
						Integrity:   *NewIntegrityLabel(),
					},
				},
				Reason: "test",
			},
		},
		TotalCount:   1,
		FilterReason: "insufficient clearance",
	}

	result := f.Overall()

	require.NotNil(t, result)
	assert.Equal(t, "empty filtered collection", result.Description)
	// Even though filtered items have tags, empty accessible should give empty labels
	assert.True(t, result.Secrecy.Label.IsEmpty(), "Empty accessible should have empty secrecy")
	assert.True(t, result.Integrity.Label.IsEmpty(), "Empty accessible should have empty integrity")
}

func TestFilteredCollectionLabeledData_Overall_WithAccessibleItems(t *testing.T) {
	tests := []struct {
		name            string
		accessible      []LabeledItem
		filtered        []FilteredItemDetail
		expectSecrecy   []Tag
		expectIntegrity []Tag
	}{
		{
			name: "only accessible items contribute to overall labels",
			accessible: []LabeledItem{
				{
					Data: "accessible",
					Labels: &LabeledResource{
						Description: "accessible-item",
						Secrecy:     *NewSecrecyLabel([]Tag{"public"}...),
						Integrity:   *NewIntegrityLabel([]Tag{"verified"}...),
					},
				},
			},
			filtered: []FilteredItemDetail{
				{
					Item: LabeledItem{
						Data: "filtered",
						Labels: &LabeledResource{
							Description: "filtered-item",
							Secrecy:     *NewSecrecyLabel([]Tag{"ultra-secret"}...),
							Integrity:   *NewIntegrityLabel([]Tag{"high-trust"}...),
						},
					},
					Reason: "test",
				},
			},
			expectSecrecy:   []Tag{"public"},
			expectIntegrity: []Tag{"verified"},
		},
		{
			name: "empty integrity on first accessible item is preserved",
			accessible: []LabeledItem{
				{
					Data: "item1",
					Labels: &LabeledResource{
						Description: "item1",
						Secrecy:     *NewSecrecyLabel([]Tag{"tag-a"}...),
						Integrity:   *NewIntegrityLabel(),
					},
				},
				{
					Data: "item2",
					Labels: &LabeledResource{
						Description: "item2",
						Secrecy:     *NewSecrecyLabel([]Tag{"tag-b"}...),
						Integrity:   *NewIntegrityLabel([]Tag{"int-x"}...),
					},
				},
			},
			filtered:        []FilteredItemDetail{},
			expectSecrecy:   []Tag{"tag-a", "tag-b"},
			expectIntegrity: []Tag{},
		},
		{
			name: "accessible items with nil labels are skipped",
			accessible: []LabeledItem{
				{Data: "item1", Labels: nil},
				{
					Data: "item2",
					Labels: &LabeledResource{
						Description: "item2",
						Secrecy:     *NewSecrecyLabel([]Tag{"conf"}...),
						Integrity:   *NewIntegrityLabel(),
					},
				},
			},
			filtered:        []FilteredItemDetail{},
			expectSecrecy:   []Tag{"conf"},
			expectIntegrity: []Tag{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)

			f := &FilteredCollectionLabeledData{
				Accessible:   tt.accessible,
				Filtered:     tt.filtered,
				TotalCount:   len(tt.accessible) + len(tt.filtered),
				FilterReason: "test",
			}

			result := f.Overall()

			require.NotNil(t, result)
			assert.Equal("filtered collection", result.Description)

			assert.ElementsMatch(tt.expectSecrecy, result.Secrecy.Label.GetTags())
			assert.ElementsMatch(tt.expectIntegrity, result.Integrity.Label.GetTags())
		})
	}
}

func TestFilteredCollectionLabeledData_ToResult(t *testing.T) {
	tests := []struct {
		name       string
		accessible []LabeledItem
		filtered   []FilteredItemDetail
		wantData   []interface{}
	}{
		{
			name:       "empty accessible returns empty slice",
			accessible: []LabeledItem{},
			filtered: []FilteredItemDetail{
				{Item: LabeledItem{Data: "filtered", Labels: NewLabeledResource("f")}, Reason: "test"},
			},
			wantData: []interface{}{},
		},
		{
			name: "returns only accessible items",
			accessible: []LabeledItem{
				{Data: "visible-1", Labels: NewLabeledResource("a")},
				{Data: "visible-2", Labels: NewLabeledResource("b")},
			},
			filtered: []FilteredItemDetail{
				{Item: LabeledItem{Data: "hidden", Labels: NewLabeledResource("c")}, Reason: "test"},
			},
			wantData: []interface{}{"visible-1", "visible-2"},
		},
		{
			name: "all items accessible",
			accessible: []LabeledItem{
				{Data: "item-1", Labels: NewLabeledResource("a")},
				{Data: "item-2", Labels: NewLabeledResource("b")},
				{Data: "item-3", Labels: NewLabeledResource("c")},
			},
			filtered: []FilteredItemDetail{},
			wantData: []interface{}{"item-1", "item-2", "item-3"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &FilteredCollectionLabeledData{
				Accessible:   tt.accessible,
				Filtered:     tt.filtered,
				TotalCount:   len(tt.accessible) + len(tt.filtered),
				FilterReason: "test",
			}

			result, err := f.ToResult()

			require.NoError(t, err)
			require.NotNil(t, result)

			resultSlice, ok := result.([]interface{})
			require.True(t, ok, "ToResult should return []interface{}")
			assert.Equal(t, tt.wantData, resultSlice)
		})
	}
}

func TestFilteredCollectionLabeledData_GetAccessibleCount(t *testing.T) {
	tests := []struct {
		name          string
		accessible    []LabeledItem
		expectedCount int
	}{
		{name: "zero accessible items", accessible: []LabeledItem{}, expectedCount: 0},
		{
			name:          "one accessible item",
			accessible:    []LabeledItem{{Data: "a", Labels: NewLabeledResource("a")}},
			expectedCount: 1,
		},
		{
			name: "multiple accessible items",
			accessible: []LabeledItem{
				{Data: "a", Labels: NewLabeledResource("a")},
				{Data: "b", Labels: NewLabeledResource("b")},
				{Data: "c", Labels: NewLabeledResource("c")},
			},
			expectedCount: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &FilteredCollectionLabeledData{
				Accessible: tt.accessible,
				Filtered:   []FilteredItemDetail{},
			}
			assert.Equal(t, tt.expectedCount, f.GetAccessibleCount())
		})
	}
}

func TestFilteredCollectionLabeledData_GetFilteredCount(t *testing.T) {
	tests := []struct {
		name          string
		filtered      []FilteredItemDetail
		expectedCount int
	}{
		{name: "zero filtered items", filtered: []FilteredItemDetail{}, expectedCount: 0},
		{
			name:          "one filtered item",
			filtered:      []FilteredItemDetail{{Item: LabeledItem{Data: "f", Labels: NewLabeledResource("f")}, Reason: "test"}},
			expectedCount: 1,
		},
		{
			name: "multiple filtered items",
			filtered: []FilteredItemDetail{
				{Item: LabeledItem{Data: "f1", Labels: NewLabeledResource("f1")}, Reason: "test"},
				{Item: LabeledItem{Data: "f2", Labels: NewLabeledResource("f2")}, Reason: "test"},
			},
			expectedCount: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &FilteredCollectionLabeledData{
				Accessible: []LabeledItem{},
				Filtered:   tt.filtered,
			}
			assert.Equal(t, tt.expectedCount, f.GetFilteredCount())
		})
	}
}

// TestFilteredCollectionLabeledData_Integration verifies that accessible and filtered
// counts are independent and that ToResult only returns accessible items.
func TestFilteredCollectionLabeledData_Integration(t *testing.T) {
	assert := assert.New(t)

	accessible := []LabeledItem{
		{
			Data: map[string]string{"name": "public-item"},
			Labels: &LabeledResource{
				Description: "public",
				Secrecy:     *NewSecrecyLabel([]Tag{"public"}...),
				Integrity:   *NewIntegrityLabel(),
			},
		},
	}
	filtered := []FilteredItemDetail{
		{
			Item: LabeledItem{
				Data: map[string]string{"name": "private-item"},
				Labels: &LabeledResource{
					Description: "private",
					Secrecy:     *NewSecrecyLabel([]Tag{"private"}...),
					Integrity:   *NewIntegrityLabel(),
				},
			},
			Reason: "test",
		},
		{
			Item: LabeledItem{
				Data: map[string]string{"name": "secret-item"},
				Labels: &LabeledResource{
					Description: "secret",
					Secrecy:     *NewSecrecyLabel([]Tag{"secret"}...),
					Integrity:   *NewIntegrityLabel(),
				},
			},
			Reason: "test",
		},
	}

	f := &FilteredCollectionLabeledData{
		Accessible:   accessible,
		Filtered:     filtered,
		TotalCount:   3,
		FilterReason: "insufficient clearance",
	}

	// Counts
	assert.Equal(1, f.GetAccessibleCount(), "Should have 1 accessible item")
	assert.Equal(2, f.GetFilteredCount(), "Should have 2 filtered items")

	// Overall should only reflect accessible labels
	overall := f.Overall()
	assert.Equal("filtered collection", overall.Description)
	assert.True(overall.Secrecy.Label.Contains("public"), "Overall should contain 'public' secrecy tag")
	assert.False(overall.Secrecy.Label.Contains("private"), "Overall should NOT contain 'private' secrecy tag")
	assert.False(overall.Secrecy.Label.Contains("secret"), "Overall should NOT contain 'secret' secrecy tag")

	// ToResult should only return accessible data
	result, err := f.ToResult()
	require.NoError(t, err)
	resultSlice, ok := result.([]interface{})
	require.True(t, ok)
	assert.Len(resultSlice, 1)
	assert.Equal(map[string]string{"name": "public-item"}, resultSlice[0])
}

// TestCollectionLabeledData_AsLabeledData verifies CollectionLabeledData implements LabeledData
func TestCollectionLabeledData_AsLabeledData(t *testing.T) {
	var _ LabeledData = &CollectionLabeledData{}
	var _ LabeledData = &SimpleLabeledData{}
	var _ LabeledData = &FilteredCollectionLabeledData{}
}
