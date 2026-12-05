package ipc

import (
	"encoding/json"
	"testing"
)

func TestLogicalSizeFromPhysical(t *testing.T) {
	tests := []struct {
		name       string
		width      int
		height     int
		scale      float64
		wantWidth  int
		wantHeight int
	}{
		{name: "scale 2", width: 2880, height: 1800, scale: 2, wantWidth: 1440, wantHeight: 900},
		{name: "fractional scale", width: 1920, height: 1080, scale: 1.25, wantWidth: 1536, wantHeight: 864},
		{name: "scale 1", width: 1920, height: 1080, scale: 1, wantWidth: 1920, wantHeight: 1080},
		{name: "zero scale fallback", width: 1920, height: 1080, scale: 0, wantWidth: 1920, wantHeight: 1080},
		{name: "negative scale fallback", width: 1920, height: 1080, scale: -1, wantWidth: 1920, wantHeight: 1080},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotWidth, gotHeight := LogicalSizeFromPhysical(tt.width, tt.height, tt.scale)
			if gotWidth != tt.wantWidth || gotHeight != tt.wantHeight {
				t.Fatalf("LogicalSizeFromPhysical(%d, %d, %v) = %d, %d; want %d, %d",
					tt.width, tt.height, tt.scale, gotWidth, gotHeight, tt.wantWidth, tt.wantHeight)
			}
		})
	}
}

func TestMonitorLogicalDimensionsUseAdditiveJSONFields(t *testing.T) {
	data, err := json.Marshal(Monitor{Width: 2880, Height: 1800, LogicalWidth: 1440, LogicalHeight: 900})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]float64{
		"width":          2880,
		"height":         1800,
		"logical_width":  1440,
		"logical_height": 900,
	} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}
}
