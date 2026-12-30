// 节点采样和连续故障段使用独立 SQLite 文件。仅持久化汇总数据与固定原因码。
package main

import (
	"database/sql"
	"errors"
)

// 监控与授权使用不同的数据库和连接池，长时间范围查询不持有业务锁。
func openHealth(path string) (*sql.DB, error) {
	dsn := path
	if path != ":memory:" {
		dsn += "?_pragma=busy_timeout(2500)&_pragma=synchronous(NORMAL)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	if path == ":memory:" {
		db.SetMaxOpenConns(1)
	}
	_, err = db.Exec(`
 PRAGMA journal_mode=WAL;
 CREATE TABLE IF NOT EXISTS samples(
   port INTEGER NOT NULL,at INTEGER NOT NULL,code TEXT NOT NULL,level TEXT NOT NULL,
   rtt REAL,n INTEGER NOT NULL,connections INTEGER NOT NULL,backoff INTEGER NOT NULL,
   PRIMARY KEY(port,at)) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS incidents(
   port INTEGER NOT NULL,start INTEGER NOT NULL,code TEXT NOT NULL,
   last INTEGER NOT NULL,checks INTEGER NOT NULL,end INTEGER NOT NULL DEFAULT 0,result TEXT NOT NULL DEFAULT '',
   PRIMARY KEY(port,start)) WITHOUT ROWID;
 CREATE UNIQUE INDEX IF NOT EXISTS one_open ON incidents(port) WHERE end=0;
 CREATE INDEX IF NOT EXISTS recent_incidents ON incidents(start DESC,port);
 CREATE INDEX IF NOT EXISTS expired_incidents ON incidents(end);
 `)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// 同一故障持续时只更新最后出现时间。观测中断和进入待机均不假定已恢复。
func updateIncident(tx *sql.Tx, s healthSample, prev int64) error {
	var code string
	err := tx.QueryRow("SELECT code FROM incidents WHERE port=? AND end=0", s.Port).Scan(&code)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	gap := prev != 0 && s.At-prev > checkStale
	if code != "" && code == s.Code && !gap {
		_, err = tx.Exec("UPDATE incidents SET last=?,checks=checks+1 WHERE port=? AND end=0", s.At, s.Port)
		return err
	}
	if code != "" {
		end, result := s.At, "changed"
		switch {
		case gap:
			end, result = prev, "interrupted"
		case s.Code == "idle":
			result = "idle"
		case s.Code == "unknown":
			result = "interrupted"
		case s.Code == "ok" || healthLevel(code) == "down" && healthLevel(s.Code) == "warning":
			result = "recovered"
		}
		if _, err = tx.Exec("UPDATE incidents SET end=?,result=? WHERE port=? AND end=0", end, result, s.Port); err != nil {
			return err
		}
	}
	if gap {
		_, err = tx.Exec("INSERT INTO incidents(port,start,code,last,checks,end,result) VALUES(?,?,'gap',?,0,?,'resumed')", s.Port, prev+checkEvery, s.At, s.At)
		if err != nil {
			return err
		}
	}
	if s.Code != "ok" && s.Code != "idle" {
		_, err = tx.Exec("INSERT INTO incidents(port,start,code,last,checks) VALUES(?,?,?,?,1)", s.Port, s.At, s.Code, s.At)
		return err
	}
	return nil
}

// 同一轮数据、故障转移与过期清理一起提交。按端口和采样时间去重，跨重启续记故障。
func saveHealth(db *sql.DB, now int64, batch []healthSample) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, s := range batch {
		s.At = now
		var prev int64
		if err = tx.QueryRow("SELECT COALESCE(MAX(at),0) FROM samples WHERE port=?", s.Port).Scan(&prev); err != nil {
			return err
		}
		if prev >= now {
			continue
		}
		if _, err = tx.Exec("INSERT INTO samples(port,at,code,level,rtt,n,connections,backoff) VALUES(?,?,?,?,?,?,?,?)",
			s.Port, now, s.Code, healthLevel(s.Code), s.RTT, s.Samples, s.Connections, s.Backoff); err != nil {
			return err
		}
		if err = updateIncident(tx, s, prev); err != nil {
			return err
		}
		if _, err = tx.Exec("DELETE FROM samples WHERE port=? AND at<?", s.Port, now-healthRetention); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("DELETE FROM incidents WHERE end>0 AND end<?", now-healthRetention); err != nil {
		return err
	}
	return tx.Commit()
}
