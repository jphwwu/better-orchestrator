package runtime

type ToolUpdate struct {
	TurnID      string
	ItemID      string
	Kind        string
	Activity    string
	Call        string
	FullCommand string
	Status      string
	ExitCode    *int
	Output      *string
	Delta       string

	Directory  string
	Background bool
}
