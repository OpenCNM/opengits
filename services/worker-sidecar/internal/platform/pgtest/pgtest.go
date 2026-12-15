package pgtest

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const EnvVar = "WORKER_TEST_DATABASE_URL"

func Pool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	baseURL := os.Getenv(EnvVar)
	if baseURL == "" {
		t.Skipf("%s 未设置——集成测试需要真实 PostgreSQL（CI 由 service container 注入）", EnvVar)
	}
	return poolFor(t, baseURL)
}

func poolFor(t *testing.T, baseURL string) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	dbName := fmt.Sprintf("wstest_%d_%d", os.Getpid(), time.Now().UnixNano())

	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatalf("pgtest: 连接失败（检查 %s）: %v", EnvVar, err)
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s`, dbName)); err != nil {
		_ = admin.Close(ctx)
		t.Fatalf("pgtest: 创建临时库失败: %v", err)
	}

	testURL, err := swapDatabase(baseURL, dbName)
	if err != nil {
		t.Fatalf("pgtest: 解析连接串失败: %v", err)
	}

	if err := applyMigrations(ctx, testURL); err != nil {
		_ = dropDatabase(ctx, baseURL, dbName)
		t.Fatalf("pgtest: 迁移执行失败: %v", err)
	}

	pool, err := pgxpool.New(ctx, testURL)
	if err != nil {
		_ = dropDatabase(ctx, baseURL, dbName)
		t.Fatalf("pgtest: 临时库连接池创建失败: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		if err := dropDatabase(context.Background(), baseURL, dbName); err != nil {
			t.Logf("pgtest: 临时库清理失败（残留 %s）: %v", dbName, err)
		}
	})
	return pool
}

func swapDatabase(baseURL, dbName string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	u.Path = "/" + dbName
	return u.String(), nil
}

func dropDatabase(ctx context.Context, baseURL, dbName string) error {
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		return err
	}
	defer admin.Close(ctx)
	_, err = admin.Exec(ctx, fmt.Sprintf(`DROP DATABASE %s WITH (FORCE)`, dbName))
	return err
}

func listPrismaMigrationFiles() (string, []string, error) {
	migrationsDir, err := findPrismaMigrationsDir()
	if err != nil {
		return "", nil, err
	}
	entries, err := os.ReadDir(migrationsDir)
	if err != nil {
		return "", nil, fmt.Errorf("读取迁移目录 %s 失败: %w", migrationsDir, err)
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sqlPath := filepath.Join(migrationsDir, e.Name(), "migration.sql")
		if info, statErr := os.Stat(sqlPath); statErr == nil && !info.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	sort.Strings(dirs)
	if len(dirs) == 0 {
		return "", nil, fmt.Errorf("迁移目录 %s 无 migration.sql 文件", migrationsDir)
	}
	return migrationsDir, dirs, nil
}

func applyMigrations(ctx context.Context, dbURL string) error {
	migrationsDir, files, err := listPrismaMigrationFiles()
	if err != nil {
		return err
	}

	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	for _, dirName := range files {
		raw, err := os.ReadFile(filepath.Join(migrationsDir, dirName, "migration.sql"))
		if err != nil {
			return err
		}
		// Execute migrations via PgConn simple protocol because extended protocol rejects multi-statement SQL.
		if _, err := conn.PgConn().Exec(ctx, string(raw)).ReadAll(); err != nil {
			return fmt.Errorf("迁移 %s/migration.sql 失败: %w", dirName, err)
		}
	}
	return nil
}

func findPrismaMigrationsDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		cand := filepath.Join(dir, "prisma", "migrations")
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			return cand, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("未找到仓库根目录（prisma/migrations）")
		}
		dir = parent
	}
}
