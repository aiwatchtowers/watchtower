package conformance

// sessionCells are the transport suite's 19 workbench-session scenarios
// (hooks normalisation, launch argv, not-found, composer, probe and watch),
// cell session/<scenario>.
func sessionCells(m *matrix, names []string) []cell {
	var out []cell
	for _, s := range m.scenarios(levelSession) {
		out = append(out, cell{id: "session/" + s, status: m.status(names, levelSession, s)})
	}
	return out
}
