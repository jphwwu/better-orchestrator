package claudecode

import "errors"

func (Backend) ValidateStartModel(model string, effort *string) error {
	if model != "" || effort != nil {
		return errors.New("Claude Code uses its configured model and reasoning settings")
	}
	return nil
}
