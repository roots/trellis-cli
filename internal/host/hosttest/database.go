package hosttest

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// The fake MariaDB knows databases' tables, each as the SQL that makes it
// (one INSERT is all that's needed), and what copying databases asks of
// it.

// zstdMagic stands in for compression.
var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

var (
	dropDBRe    = regexp.MustCompile("DROP DATABASE IF EXISTS `([^`]+)`")
	schemaRe    = regexp.MustCompile("TABLE_SCHEMA = '([^']+)'")
	moveRe      = regexp.MustCompile("`([^`]+)`\\.`([^`]+)` TO `([^`]+)`\\.`([^`]+)`")
	dumpTableRe = regexp.MustCompile("CREATE TABLE `([^`]+)`")
)

// SetTables makes database db hold tables: their names and SQL.
func (f *Fake) SetTables(db string, tables map[string]string) {
	f.Databases[db] = true
	f.Tables[db] = tables
}

// copying answers package content's statements.
func (f *Fake) copying(sql string) ([]byte, error) {
	if strings.Contains(sql, "information_schema.TRIGGERS") {
		var b strings.Builder
		seen := map[string]bool{}
		for _, m := range schemaRe.FindAllStringSubmatch(sql, -1) {
			db := m[1]
			if seen[db] {
				continue
			}
			seen[db] = true
			n := 0
			if f.Databases[db] {
				n = 1
			}
			fmt.Fprintf(&b, "database %d\n", n)
			for _, t := range slices.Sorted(maps.Keys(f.Tables[db])) {
				if strings.HasPrefix(f.Tables[db][t], "VIEW") {
					fmt.Fprintf(&b, "fixed %s\n", t)
				} else {
					fmt.Fprintf(&b, "table %s\n", t)
				}
			}
			fmt.Fprintf(&b, "bytes %d\n", 1000*len(f.Tables[db]))
		}
		return []byte(b.String()), nil
	}
	for _, line := range strings.Split(sql, ";\n") {
		if m := dropDBRe.FindStringSubmatch(line); m != nil {
			delete(f.Databases, m[1])
			delete(f.Tables, m[1])
		}
		if m := createDBRe.FindStringSubmatch(line); m != nil {
			f.Databases[m[1]] = true
		}
		if !strings.Contains(line, "RENAME TABLE") {
			continue
		}
		if f.RenameFails != "" {
			return nil, errors.New(f.RenameFails)
		}
		// All of them, or none.
		next := map[string]map[string]string{}
		for db, t := range f.Tables {
			next[db] = maps.Clone(t)
		}
		for _, m := range moveRe.FindAllStringSubmatch(line, -1) {
			if _, ok := next[m[1]][m[2]]; !ok {
				return nil, fmt.Errorf("ERROR 1146: no table %s.%s", m[1], m[2])
			}
			if _, ok := next[m[3]][m[4]]; ok || !f.Databases[m[3]] {
				return nil, fmt.Errorf("ERROR 1050: can't make %s.%s", m[3], m[4])
			}
			if next[m[3]] == nil {
				next[m[3]] = map[string]string{}
			}
			next[m[3]][m[4]] = next[m[1]][m[2]]
			delete(next[m[1]], m[2])
		}
		f.Tables = next
	}
	return nil, nil
}

// dump is mariadb-dump: tables' SQL, each after its CREATE TABLE.
func (f *Fake) dump(argv []string) ([]byte, error) {
	db := argv[len(argv)-1]
	var b strings.Builder
	b.WriteString("/*M!999999\\- enable the sandbox mode */\n-- MariaDB dump 10.20\n")
	for _, t := range slices.Sorted(maps.Keys(f.Tables[db])) {
		fmt.Fprintf(&b, "CREATE TABLE `%s` ();\n", t)
		if !slices.Contains(argv, "--ignore-table-data="+db+"."+t) {
			b.WriteString(f.Tables[db][t] + "\n")
		}
	}
	if f.DumpFails {
		return []byte(b.String()), errors.New("mariadb-dump: Lost connection")
	}
	if !f.DumpCut {
		b.WriteString("-- Dump completed\n")
	}
	return []byte(b.String()), nil
}

// load is mariadb reading a dump into db.
func (f *Fake) load(db, sql string) error {
	if !f.Databases[db] {
		return fmt.Errorf("ERROR 1049: unknown database %s", db)
	}
	if strings.Contains(sql, "SYNTAX ERROR") {
		return errors.New("ERROR 1064 (42000): you have an error in your SQL syntax")
	}
	if f.Tables[db] == nil {
		f.Tables[db] = map[string]string{}
	}
	parts := dumpTableRe.FindAllStringSubmatchIndex(sql, -1)
	for i, p := range parts {
		end := len(sql)
		if i+1 < len(parts) {
			end = parts[i+1][0]
		}
		body := sql[p[1]:end]
		body = strings.TrimPrefix(body, " ();\n")
		body, _, _ = strings.Cut(body, "-- Dump completed")
		f.Tables[db][sql[p[2]:p[3]]] = strings.TrimRight(body, "\n")
	}
	return nil
}
