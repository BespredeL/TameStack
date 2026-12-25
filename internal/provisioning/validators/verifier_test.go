package validators

import (
	"context"
	"strings"
	"testing"

	"tamestack/internal/provisioning/models"
)

func TestBuildPHPCheckCommandsEscapesArguments(t *testing.T) {
	cliCmd, fpmCmd := buildPHPCheckCommands("8.3")
	if !strings.Contains(cliCmd, "'php8.3' -v") {
		t.Fatalf("unexpected CLI command: %s", cliCmd)
	}
	if !strings.Contains(fpmCmd, "'php8.3-fpm'") || !strings.Contains(fpmCmd, "'php83-php-fpm'") {
		t.Fatalf("unexpected FPM command: %s", fpmCmd)
	}
}

func TestVerifyEnvironmentRejectsInvalidPHPVersionWithoutSSH(t *testing.T) {
	bp := models.Blueprint{
		PHP: models.PHPSpec{
			Versions: []models.VersionSpec{
				{Version: "8.3; id"},
			},
		},
	}

	checks := VerifyEnvironment(context.Background(), nil, bp)
	if len(checks) != 1 {
		t.Fatalf("got %d checks, want 1", len(checks))
	}
	if checks[0].Passed {
		t.Fatalf("expected invalid PHP version check to fail, got passed: %+v", checks[0])
	}
	if !strings.Contains(checks[0].Message, "Некорректная версия PHP") {
		t.Fatalf("unexpected check message: %s", checks[0].Message)
	}
}
