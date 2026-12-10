package board

func validCoderRemovalShape(q AnswerRequest) bool {
	return q.Action == ActionRemoveCoder && validOwnerActionID(q.ActionID) &&
		q.Item == "" && q.Option == "" && q.Text == "" && q.Kind == "question" &&
		validHandle(q.Handle) && q.Handle != reservedHuman &&
		(q.Session == "" || validHandle(q.Session)) && q.Generation == "" &&
		q.Reason == "" && q.Disposition == "" && q.PR == "" && q.Expect == "" &&
		len(q.Context) == 0 && len(q.Labels) == 0
}

// removableTeamRole is the single role gate shared by the row and the owner
// action. Only coders qualify now; another role needs an explicit slice.
func removableTeamRole(role string) bool {
	return role == "coder"
}
