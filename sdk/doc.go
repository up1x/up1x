// Package sdk writes up1x plugins in Go.
//
// A plugin is a program the kernel starts and talks to over stdin and
// stdout with the plugin protocol (JSON-RPC 2.0, one message per line). A
// Server answers the handshake, health checks and shutdown, and routes each
// action/invoke and action/dryRun to the handler registered for its kind and
// action. Every handler must have a Definition in the plugin's Package: the
// kernel only invokes actions it knows from a Definition.
//
//	s := sdk.NewServer(sdk.Info{Name: "hello", Version: "0.1.0", Kinds: []string{"Greeting"}})
//	s.Action("Greeting", "say", func(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
//		return &sdk.Result{Outputs: map[string]any{"text": "hello"}}, nil
//	})
//	os.Exit(s.Main())
//
// A handler's context is cancelled when the kernel sends action/cancel and
// when the deadline of the invoke passes. A handler that returns the
// context's error answers with the reason Cancelled. One that knows that nothing
// of the action runs any more returns Ended instead, so that an action that ran
// out of time fails its Run rather than leaves the outcome unknown.
//
// Numbers in inputs, specs and outputs are json.Number. The kernel refuses
// outputs whose numbers are not safe integers or do not keep their value in
// canonical form; write such numbers as strings.
package sdk
