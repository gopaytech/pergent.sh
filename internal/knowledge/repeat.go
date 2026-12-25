package knowledge

import "context"

// Repeatable returns the docs of an earlier lookup whose calls can be made again:
// those that were read, or dropped for their size. ok is false when a doc is
// missing among them, because a key was removed from its arguments, or because an
// older release read it by its link.
func Repeatable(rows []Row) (docs []Row, ok bool) {
	ok = true
	for _, r := range rows {
		switch {
		case r.Result != ResultRead && r.Result != ResultDropped:
		case r.Redacted || r.Arguments == "":
			ok = false
		default:
			docs = append(docs, r)
		}
	}
	return docs, ok
}

// Repeat makes the calls of docs again (Repeatable), all at the same time, and
// asks no model: each doc keeps its name and its reason. The docs that could be
// read are in the outcome also when others failed or when ctx ended, because a
// model chose them before. A panic gives NoteInternal and the rows so far.
func (l *Lookup) Repeat(ctx context.Context, docs []Row, o Offered) (out Outcome) {
	c := l.newCalls(o, "")
	defer func() {
		if recover() != nil {
			l.logPanic()
			out = c.panicked()
		}
	}()
	defer c.close()
	var todo []newCall
	for _, d := range docs { // each gets one row, so the rows are in this order
		var call newCall
		problem := reasonOff
		tool, on := o.find(d.SourceID, d.Tool)
		if on {
			call, problem = c.add(tool, d.Arguments)
		}
		if problem != "" {
			d.Result, d.Reason, d.Chars, d.ReadAt = ResultFailed, problem, 0, l.now()
			c.addRow(d, tool)
			continue
		}
		c.rows[call.row].Name = d.Name
		todo = append(todo, call)
	}
	if !c.run(ctx, todo) {
		return c.panicked()
	}
	out = Outcome{Rows: c.rows, Ended: true}
	for i, d := range docs {
		row := &c.rows[i]
		if row.Result == ResultFailed {
			out.Ended = false
			continue
		}
		row.Result, row.Reason = ResultRead, d.Reason
		out.Docs = append(out.Docs, Doc{Row: *row, Text: c.texts[i]})
	}
	switch {
	case out.Ended:
		out.Note = NoteSame
	case len(out.Docs) == 0 && ctx.Err() != nil:
		out.Note = NoteLimit
	}
	return out
}
