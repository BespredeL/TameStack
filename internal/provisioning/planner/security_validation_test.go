package planner

import (
	"testing"

	"tamestack/internal/provisioning/inventory"
	"tamestack/internal/provisioning/models"
)

func TestGeneratePlanRejectsUnsafePHPInputs(t *testing.T) {
	tests := []struct {
		name      string
		version   string
		extension string
	}{
		{
			name:    "shell metacharacters in PHP version",
			version: "8.2; touch /tmp/tamestack-audit",
		},
		{
			name:      "shell metacharacters in extension",
			version:   "8.2",
			extension: "curl; touch /tmp/tamestack-audit",
		},
		{
			name:      "command substitution in extension",
			version:   "8.2",
			extension: "$(id)",
		},
		{
			name:      "option injection in extension",
			version:   "8.2",
			extension: "--help",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv := &inventory.ServerInventory{
				Distro:  "ubuntu",
				Family:  "debian",
				Version: "24.04",
				Arch:    "amd64",
				SSHPort: 22,
			}
			bp := models.Blueprint{
				Profile: "custom",
				PHP: models.PHPSpec{
					Versions: []models.VersionSpec{{
						Version:    tt.version,
						Extensions: []string{tt.extension},
					}},
				},
			}

			plan, err := GeneratePlan("srv-audit", inv, bp)
			if err == nil {
				t.Fatalf("GeneratePlan accepted unsafe PHP input; generated packages: %v", plan.PackagesToInstall)
			}
		})
	}
}
