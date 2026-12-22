package gitrepo

import (
	"strings"
	"testing"
)

func TestOutline(t *testing.T) {
	src := strings.Join([]string{
		"using System;",
		"",
		"namespace Remundo.Reprocessor.RabbitMq;",
		"",
		"public class ServiceBusDeadLetterMigration",
		"{",
		"    private readonly AppSettings _appSettings;",
		"    public bool Applies(string a, string b) =>",
		"        !string.IsNullOrWhiteSpace(a);",
		"    public async Task<int> MoveAsync(string q, CancellationToken ct = default)",
		"    {",
		"        var waiting = await DeadLetterCountAsync(q, ct);",
		"        return 0;",
		"    }",
		"    public string Name { get; set; }",
		"}",
	}, "\n")
	out := Outline(src)
	for _, want := range []string{"3: namespace", "5: public class", "8:     public bool Applies", "10:     public async Task<int> MoveAsync", "15:     public string Name"} {
		if !strings.Contains(out, want) {
			t.Errorf("outline missing %q in:\n%s", want, out)
		}
	}
	for _, bad := range []string{"var waiting", "return 0", "_appSettings"} {
		if strings.Contains(out, bad) {
			t.Errorf("outline should not contain %q in:\n%s", bad, out)
		}
	}
}
