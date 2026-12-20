package main

func init() {
	registerCommand("eval", "replay a gateway dataset and score the replies", runEval)
	registerCommand("eval-runner", "claim replays queued in the gateway's dashboard and run them", runEvalRunner)
}
