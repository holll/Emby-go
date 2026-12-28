package server

// taskProgress contains only counters; paths, titles and failure samples stay
// on the individual task screens. Scan counters are scoped to one library.
type taskProgress struct {
	Done         int `json:"done"`
	Total        int `json:"total"`
	LibraryIndex int `json:"library_index,omitempty"`
	Libraries    int `json:"libraries,omitempty"`
}

// activeTaskProgress reads each executor under its existing state lock, without
// holding taskMu: several executors register tasks while holding their lock.
// IDs, not task types, match progress to the row for that particular run.
func (a *App) activeTaskProgress() map[int64]*taskProgress {
	progress := make(map[int64]*taskProgress)
	add := func(id int64, running bool, done, total int) {
		if id != 0 && running {
			progress[id] = &taskProgress{Done: done, Total: total}
		}
	}

	a.scanMu.RLock()
	if s := &a.scanStatus; s.TaskID != 0 && s.Running {
		progress[s.TaskID] = &taskProgress{Done: s.Done, Total: s.Total, LibraryIndex: s.LibraryIndex, Libraries: s.Libraries}
	}
	a.scanMu.RUnlock()
	a.probeTaskMu.RLock()
	p := &a.probeStatus
	add(p.taskID, p.Running, p.Done, p.Total)
	a.probeTaskMu.RUnlock()
	a.scrapeTaskMu.RLock()
	s := &a.scrapeStatus
	add(s.taskID, s.Running, s.Done, s.Total)
	a.scrapeTaskMu.RUnlock()
	a.translation.mu.RLock()
	t := &a.translation.status
	add(t.TaskID, t.Running, t.Done, t.Total)
	a.translation.mu.RUnlock()
	a.sprites.mu.RLock()
	v := &a.sprites.status
	add(v.TaskID, v.Running, v.Done, v.Total)
	a.sprites.mu.RUnlock()
	a.artwork.mu.RLock()
	i := &a.artwork.status
	add(i.TaskID, i.Running, i.Done, i.Total)
	a.artwork.mu.RUnlock()
	a.coverTaskMu.RLock()
	c := &a.coverStatus
	add(c.TaskID, c.Running, c.Done, c.Total)
	a.coverTaskMu.RUnlock()
	return progress
}
