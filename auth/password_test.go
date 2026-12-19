package auth

import "testing"

// TestHashAndVerifyPassword 覆盖正确口令通过、错误口令拒绝、散列格式错误报错。
func TestHashAndVerifyPassword(t *testing.T) {
	encoded, err := HashPassword("s3cret-pw")
	if err != nil {
		t.Fatalf("HashPassword 失败: %v", err)
	}
	if encoded == "s3cret-pw" {
		t.Fatal("散列串不应等于明文口令")
	}

	ok, err := VerifyPassword("s3cret-pw", encoded)
	if err != nil {
		t.Fatalf("VerifyPassword 失败: %v", err)
	}
	if !ok {
		t.Fatal("正确口令应校验通过")
	}

	ok, err = VerifyPassword("wrong-pw", encoded)
	if err != nil {
		t.Fatalf("错误口令不应返回错误: %v", err)
	}
	if ok {
		t.Fatal("错误口令应校验失败")
	}
}

// TestVerifyPasswordRejectsUnknownFormat 覆盖非 argon2id 编码串与参数损坏。
func TestVerifyPasswordRejectsUnknownFormat(t *testing.T) {
	for _, encoded := range []string{"", "plain", "bcrypt$1$2$3$4$5", "argon2id$1$2$notanumber$x$y"} {
		ok, err := VerifyPassword("pw", encoded)
		if ok {
			t.Fatalf("编码串 %q 不应校验通过", encoded)
		}
		if err == nil {
			t.Fatalf("编码串 %q 应返回格式错误", encoded)
		}
	}
}

// TestHashPasswordSaltsAreUnique 确认同一口令两次散列结果不同（salt 随机）。
func TestHashPasswordSaltsAreUnique(t *testing.T) {
	a, err := HashPassword("same-pw")
	if err != nil {
		t.Fatalf("HashPassword 失败: %v", err)
	}
	b, err := HashPassword("same-pw")
	if err != nil {
		t.Fatalf("HashPassword 失败: %v", err)
	}
	if a == b {
		t.Fatal("同一口令的两次散列应因随机 salt 而不同")
	}
}

// TestVerifyPasswordRejectsEmptyHashAndBadParams 覆盖空散列绕过与参数越界：
// 修复前 `argon2id$1$64$4$c2FsdA$` 会让 ConstantTimeCompare([],[])==1 返回 true；
// t=0/p=0 会让 argon2.IDKey panic；m 过大可致 OOM。
func TestVerifyPasswordRejectsEmptyHashAndBadParams(t *testing.T) {
	cases := []string{
		"argon2id$1$64$4$c2FsdA$",                        // 空散列：曾被误判通过
		"argon2id$0$65536$4$c2FsdA$YWJjZGVm",             // t=0 → panic 面
		"argon2id$1$65536$0$c2FsdA$YWJjZGVm",             // p=0 → panic 面
		"argon2id$1$999999999$4$c2FsdA$YWJjZGVm",         // m 超上限 → OOM 面
		"argon2id$1$65536$4$c2FsdA$YWJj",                 // 散列过短（<16B）
		"argon2id$1$65536$4$c2Fs$YWJjZGVmZ2hpamtsbW5vcA", // salt 过短（<8B）
	}
	for _, encoded := range cases {
		ok, err := VerifyPassword("anything", encoded)
		if ok {
			t.Errorf("编码串 %q 不应校验通过", encoded)
		}
		if err == nil {
			t.Errorf("编码串 %q 应返回错误", encoded)
		}
	}
}
