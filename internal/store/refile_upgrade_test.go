package store

import "testing"

func TestRefileUpgrade(t *testing.T) {
	s := openOld(t, [2]string{"0001_init.sql", step1}, [2]string{"0002_shows.sql"}, [2]string{"0003_watching.sql", step3}, [2]string{"0004_search.sql", step4}, [2]string{"0005_keeping.sql"}, [2]string{"0006_deleting.sql", step6}, [2]string{"0007_subtitles.sql", "INSERT INTO show_file VALUES (1,'Films/poster.jpg','films','artwork',10,NULL); PRAGMA user_version=7;"})
	var v, f, sh, fk int
	must(t, s.db.QueryRow("SELECT (SELECT user_version FROM pragma_user_version), (SELECT count(*) FROM file),(SELECT count(*) FROM show_file),(SELECT count(*) FROM pragma_foreign_key_check)").Scan(&v, &f, &sh, &fk))
	if v != 10 || f != 2 || sh != 1 || fk != 0 {
		t.Fatalf("schema %d, files %d, show files %d, foreign key errors %d", v, f, sh, fk)
	}
	wantDoomed(t, s, 4)
}
