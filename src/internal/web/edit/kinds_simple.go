// This file holds the builders for string, hash, list and set edits.

package edit

// buildStringSet plans SET with KEEPTTL so an edit keeps the key's expiry.
func buildStringSet(c Change) (Plan, error) {
	v, err := value(c, "value")
	if err != nil {
		return Plan{}, err
	}
	sum, err := oldSum(c)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{{"SET", c.Key, v, "KEEPTTL"}},
		Guard:    Guard{GuardSum, []string{"GET", c.Key}, sum},
	}, nil
}

// buildHashSet plans changing the value of an existing hash field.
func buildHashSet(c Change) (Plan, error) {
	f, err := name(c, "field")
	if err != nil {
		return Plan{}, err
	}
	v, err := value(c, "value")
	if err != nil {
		return Plan{}, err
	}
	sum, err := oldSum(c)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{{"HSET", c.Key, f, v}},
		Guard:    Guard{GuardSum, []string{"HGET", c.Key, f}, sum},
	}, nil
}

// buildHashAdd plans adding a hash field that must not exist yet.
func buildHashAdd(c Change) (Plan, error) {
	f, err := name(c, "field")
	if err != nil {
		return Plan{}, err
	}
	v, err := value(c, "value")
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{{"HSET", c.Key, f, v}},
		Guard:    Guard{GuardAbsent, []string{"HEXISTS", c.Key, f}, ""},
	}, nil
}

// buildHashRenameField plans moving a field's value to a new name. The value
// is a placeholder the caller fills from the guard read (see Plan).
func buildHashRenameField(c Change) (Plan, error) {
	f, err := name(c, "field")
	if err != nil {
		return Plan{}, err
	}
	nf, err := name(c, "newfield")
	if err != nil {
		return Plan{}, err
	}
	if nf == f {
		return Plan{}, invalid("newfield equals field")
	}
	sum, err := oldSum(c)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{{"HSET", c.Key, nf, valuePlaceholder}, {"HDEL", c.Key, f}},
		Guard:    Guard{GuardSum, []string{"HGET", c.Key, f}, sum},
		Absent:   []string{"HEXISTS", c.Key, nf},
		// The old name is removed, but the new one is added, so the hash
		// cannot end up empty.
	}, nil
}

// buildHashFieldTTL plans HEXPIRE, or HPERSIST when seconds is empty or 0.
func buildHashFieldTTL(c Change) (Plan, error) {
	f, err := name(c, "field")
	if err != nil {
		return Plan{}, err
	}
	secs := c.Args["seconds"]
	if secs == "" {
		secs = "0"
	}
	n, err := integer(Change{Args: map[string]string{"seconds": secs}}, "seconds")
	if err != nil {
		return Plan{}, err
	}
	if n[0] == '-' {
		return Plan{}, invalid("seconds must not be negative")
	}
	cmd := []string{"HEXPIRE", c.Key, n, "FIELDS", "1", f}
	if n == "0" {
		cmd = []string{"HPERSIST", c.Key, "FIELDS", "1", f}
	}
	return Plan{
		Commands: [][]string{cmd},
		Guard:    Guard{GuardExists, []string{"HEXISTS", c.Key, f}, ""},
	}, nil
}

// buildHashDel plans removing a hash field.
func buildHashDel(c Change) (Plan, error) {
	f, err := name(c, "field")
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands:       [][]string{{"HDEL", c.Key, f}},
		Guard:          Guard{GuardExists, []string{"HEXISTS", c.Key, f}, ""},
		RemovesElement: true,
	}, nil
}

// buildListSet plans replacing the element at an index.
func buildListSet(c Change) (Plan, error) {
	i, err := integer(c, "index")
	if err != nil {
		return Plan{}, err
	}
	v, err := value(c, "value")
	if err != nil {
		return Plan{}, err
	}
	sum, err := oldSum(c)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{{"LSET", c.Key, i, v}},
		Guard:    Guard{GuardSum, []string{"LINDEX", c.Key, i}, sum},
	}, nil
}

// buildListPush plans pushing a value at the head or tail of a list.
func buildListPush(c Change) (Plan, error) {
	var cmd string
	switch c.Args["end"] {
	case "head":
		cmd = "LPUSH"
	case "tail":
		cmd = "RPUSH"
	default:
		return Plan{}, invalid("end must be head or tail")
	}
	v, err := value(c, "value")
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{{cmd, c.Key, v}},
		Guard:    Guard{GuardType, []string{"TYPE", c.Key}, "list"},
	}, nil
}

// buildListDel plans removing the element at an index: LSET writes a unique
// marker, then LREM removes it, so only that position goes.
func buildListDel(c Change) (Plan, error) {
	i, err := integer(c, "index")
	if err != nil {
		return Plan{}, err
	}
	sum, err := oldSum(c)
	if err != nil {
		return Plan{}, err
	}
	if c.Nonce == "" {
		return Plan{}, invalid("nonce is required")
	}
	marker := listDeletedPrefix + c.Nonce
	return Plan{
		Commands:       [][]string{{"LSET", c.Key, i, marker}, {"LREM", c.Key, "1", marker}},
		Guard:          Guard{GuardSum, []string{"LINDEX", c.Key, i}, sum},
		RemovesElement: true,
	}, nil
}

// buildSetAdd plans adding a member that must not be in the set yet.
func buildSetAdd(c Change) (Plan, error) {
	m, err := name(c, "member")
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands: [][]string{{"SADD", c.Key, m}},
		Guard:    Guard{GuardAbsent, []string{"SISMEMBER", c.Key, m}, ""},
	}, nil
}

// buildSetRename plans replacing a member with a new one.
func buildSetRename(c Change) (Plan, error) {
	m, err := name(c, "member")
	if err != nil {
		return Plan{}, err
	}
	nm, err := name(c, "newmember")
	if err != nil {
		return Plan{}, err
	}
	if nm == m {
		return Plan{}, invalid("newmember equals member")
	}
	return Plan{
		Commands:       [][]string{{"SREM", c.Key, m}, {"SADD", c.Key, nm}},
		Guard:          Guard{GuardExists, []string{"SISMEMBER", c.Key, m}, ""},
		RemovesElement: true,
	}, nil
}

// buildSetDel plans removing a set member.
func buildSetDel(c Change) (Plan, error) {
	m, err := name(c, "member")
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Commands:       [][]string{{"SREM", c.Key, m}},
		Guard:          Guard{GuardExists, []string{"SISMEMBER", c.Key, m}, ""},
		RemovesElement: true,
	}, nil
}
