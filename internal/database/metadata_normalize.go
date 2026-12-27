package database

import "strings"

func normalizeSeriesStatus(value string) string {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "ENDED":
		return "ENDED"
	case "ABANDONED":
		return "ABANDONED"
	case "HIATUS":
		return "HIATUS"
	default:
		return "ONGOING"
	}
}

func normalizeReadingDirection(value string) string {
	direction := strings.ToUpper(strings.TrimSpace(value))
	switch direction {
	case "LEFT_TO_RIGHT", "RIGHT_TO_LEFT", "VERTICAL", "WEBTOON":
		return direction
	default:
		return ""
	}
}

func cleanStringSlice(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		key := strings.ToLower(v)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, v)
	}
	return out
}

func cleanAuthors(items []Author) []Author {
	out := make([]Author, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		name := strings.TrimSpace(item.Name)
		role := strings.ToLower(strings.TrimSpace(item.Role))
		if name == "" {
			continue
		}
		if role == "" {
			role = "writer"
		}
		key := strings.ToLower(name) + "\x00" + role
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, Author{Name: name, Role: role})
	}
	return out
}

func cleanAlternateTitles(items []AlternateTitle) []AlternateTitle {
	out := make([]AlternateTitle, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		title := strings.TrimSpace(item.Title)
		label := strings.TrimSpace(item.Label)
		if title == "" {
			continue
		}
		if label == "" {
			label = "别名"
		}
		key := strings.ToLower(label) + "\x00" + strings.ToLower(title)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, AlternateTitle{Label: label, Title: title})
	}
	return out
}

func cleanWebLinks(items []WebLink) []WebLink {
	out := make([]WebLink, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		label := strings.TrimSpace(item.Label)
		url := strings.TrimSpace(item.URL)
		if url == "" {
			continue
		}
		if label == "" {
			label = "Link"
		}
		if seen[url] {
			continue
		}
		seen[url] = true
		out = append(out, WebLink{Label: label, URL: url})
	}
	return out
}

func cleanScrapeCandidates(items []ScrapeCandidateSummary) []ScrapeCandidateSummary {
	out := make([]ScrapeCandidateSummary, 0, min(3, len(items)))
	seen := make(map[int64]bool, len(items))
	for _, item := range items {
		if item.SubjectID <= 0 || seen[item.SubjectID] {
			continue
		}
		seen[item.SubjectID] = true
		item.Name = strings.TrimSpace(item.Name)
		item.NameCN = strings.TrimSpace(item.NameCN)
		item.Authors = cleanStringSlice(item.Authors)
		item.PlatformLabel = strings.TrimSpace(item.PlatformLabel)
		item.CoverURL = strings.TrimSpace(item.CoverURL)
		item.Reason = strings.TrimSpace(item.Reason)
		if item.TotalVolumes != nil {
			v := *item.TotalVolumes
			if v > 0 {
				item.TotalVolumes = &v
			} else {
				item.TotalVolumes = nil
			}
		}
		if item.Score != nil {
			s := *item.Score
			item.Score = &s
		}
		out = append(out, item)
		if len(out) >= 3 {
			break
		}
	}
	return out
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func nullableInt64Ptr(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullableIntPtr(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullableFloat64Ptr(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullableStringPtr(v *string) any {
	if v == nil || *v == "" {
		return nil
	}
	return *v
}
