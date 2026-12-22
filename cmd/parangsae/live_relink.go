package main

type liveLineagePlace struct {
	root       string
	superseded bool
}

func (st *liveRuntimeState) supersededFilings() map[string]bool {
	superseded := make(map[string]bool)
	for _, f := range st.filings {
		if f.parent != "" {
			superseded[f.parent] = true
		}
	}
	return superseded
}

func (st *liveRuntimeState) lineagePlaces(rceptNos []string) map[string]liveLineagePlace {
	superseded := st.supersededFilings()
	places := make(map[string]liveLineagePlace, len(rceptNos))
	for _, rc := range rceptNos {
		places[rc] = liveLineagePlace{root: st.lineageRoot(rc), superseded: superseded[rc]}
	}
	return places
}

func (st *liveRuntimeState) reopenRelinkedFilings(before map[string]liveLineagePlace) bool {
	superseded := st.supersededFilings()
	reopened := false
	for rc, was := range before {
		f := st.filings[rc]
		released := was.superseded && !superseded[rc]
		if f.status != liveFilingDone || (st.lineageRoot(rc) == was.root && !released) {
			continue
		}
		f.status = liveFilingActive
		st.filings[rc] = f
		delete(st.seenRcept, rc)
		reopened = true
	}
	return reopened
}
