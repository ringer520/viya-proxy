package main

// Old v3 exports contained the removed monitoring feature. Drop only those
// known tables; unknown tables must still fail normal archive validation.
// schema.go no longer recreates them: filtering here is what keeps pre-removal
// archives importable, so a fresh install does not carry empty dead tables.
func activeArchiveTables(tables []tableDump) []tableDump {
	active := make([]tableDump, 0, len(tables))
	for _, table := range tables {
		// config_revisions was removed: archives exported by older builds may
		// still contain it, so silently drop it instead of rejecting the import.
		// site_access_events is the retired per-request log; statistics live in
		// traffic_hours and site_error_hours now.
		if table.Name == "monitors" || table.Name == "monitor_samples" || table.Name == "config_revisions" || table.Name == "site_access_events" {
			continue
		}
		if table.Name == "proxy_hosts" {
			table = stripRetiredFileHosts(table)
		}
		active = append(active, table)
	}
	return active
}

func stripRetiredFileHosts(table tableDump) tableDump {
	typeCol := -1
	for i, col := range table.Columns {
		if col == "type" {
			typeCol = i
			break
		}
	}
	if typeCol < 0 {
		return table
	}
	kept := make([][]configCell, 0, len(table.Rows))
	for _, row := range table.Rows {
		if typeCol < len(row) && row[typeCol].Value == "files" {
			continue
		}
		kept = append(kept, row)
	}
	table.Rows = kept
	return table
}
