package main

import (
	"strings"
	"testing"
)

const java = `
  private static final String LIMIT = "35" + "00";

  @Option(
      name = "first",
      oldName = "zero",
      defaultValue =
          // A comment.
          "a,"
              + "b",
      allowMultiple = true,
      converter = CommaSeparatedNonEmptyOptionListConverter.class,
      help = "Text with a comma, and = signs.")
  public List<String> first;

  @Option(
      name = "second",
      defaultValue = FlagConstants.SECOND,
      help = "")
  public abstract boolean getSecond();

  @Option(
      name = "third",
      defaultValue = LIMIT,
      help =
          "Not oldName = \\"x\\", and not "
              + "allowMultiple = true.")
  public int third;
`

func TestParse(t *testing.T) {
	got, err := parse(java, `public static final String SECOND = "true";`)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]option{
		"first":  {javaType: "List<String>", defaultValue: "a,b", oldName: "zero", accumulates: true, converter: "CommaSeparatedNonEmptyOptionListConverter"},
		"second": {javaType: "boolean", defaultValue: "true"},
		"third":  {javaType: "int", defaultValue: "3500"},
	} {
		if got[name] != want {
			t.Errorf("%s = %+v, want %+v", name, got[name], want)
		}
	}
}

func TestParseFailsOnWhatItCannotRead(t *testing.T) {
	for name, source := range map[string]string{
		"no options":       "class Empty {}",
		"another layout":   java + "\n  @Option(name = \"fourth\", defaultValue = \"1\")\n  public int fourth;\n",
		"unknown constant": java,
		"mixed constant":   java,
	} {
		consts := `String SECOND = "true";`
		if name == "unknown constant" {
			consts = `String SECOND = OTHER;`
		}
		if name == "mixed constant" {
			consts = `String SECOND = OTHER + "true";`
		}
		if _, err := parse(source, consts); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestTableRefusesAnUnknownConverter(t *testing.T) {
	_, err := table([]string{"1"}, []map[string]option{{"flag": {javaType: "List<String>", converter: "New"}}})
	if err == nil || !strings.Contains(err.Error(), `unknown converter "New"`) {
		t.Errorf("error = %v", err)
	}
}

func TestTableRefusesAChangedDefinition(t *testing.T) {
	_, err := table([]string{"1", "2"}, []map[string]option{
		{"flag": {javaType: "int", defaultValue: "1"}},
		{"flag": {javaType: "boolean", defaultValue: "true"}},
	})
	if err == nil || !strings.Contains(err.Error(), "changed between releases") {
		t.Errorf("error = %v", err)
	}
}
