package main

import "context"

// runDiagnose prints the shared service's diagnosis of one request: the same
// content as the MCP tool diagnose_request.
func runDiagnose(ctx context.Context, args []string) error {
	if len(args) != 1 || args[0] == "" || args[0][0] == '-' {
		return commandUsageError("diagnose")
	}

	client, err := sharedClient(ctx)
	if err != nil {
		return err
	}

	return printJSON(client.Diagnose(ctx, args[0]))
}
