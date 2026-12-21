package event

import "testing"

func TestExtractParentRceptNoAndHelpers(t *testing.T) {
	if !IsValidRceptNoDigits("20240913000040") {
		t.Fatal("expected valid 14-digit rcept_no")
	}
	if IsValidRceptNoDigits("20240231000001") || IsValidRceptNoDigits("2024091300004") || IsValidRceptNoDigits("2024091300004a") {
		t.Fatal("expected invalid rcept_no tokens to be rejected")
	}
	if !IsAmendmentTitle("[기재정정]공개매수신고서") || !IsAmendmentTitle("[발행조건확정]주요사항보고서(유상증자결정)") {
		t.Fatal("expected amendment titles to match")
	}
	if IsAmendmentTitle("공개매수신고서") || IsAmendmentTitle("주요사항보고서(유상증자결정)") {
		t.Fatal("expected initial titles not to match IsAmendmentTitle")
	}

	if got := ExtractParentRceptNo("과거 20230512000123 이력", "20240701000100"); got != "" {
		t.Fatalf("unanchored token must return empty, got %q", got)
	}
	if got := ExtractParentRceptNo("대항 공개매수신고서 접수번호 20240913000001", "20241004000100"); got != "" {
		t.Fatalf("rival-cued token must return empty, got %q", got)
	}
	if got := ExtractParentRceptNo("최초 신고서 접수번호 : 20240913000040\n대항 공개매수 접수번호 20241004000100", "20241011000150"); got != "20240913000040" {
		t.Fatalf("expected 20240913000040, got %q", got)
	}
}

func TestExtractParentRceptNoRivalCueAcrossFullLineAndTimestampTokens(t *testing.T) {
	rival := "대항 공개매수자가 별도로 제출한 신고서와 무관하게 아래 사항을 기재함 최초 접수번호 20240913000001"
	if got := ExtractParentRceptNo(rival, "20241004000100"); got != "" {
		t.Fatalf("rival cue earlier on the same line must reject, got %q", got)
	}
	if got := ExtractParentRceptNo("최초 제출 일시 20240913093015", "20241004000100"); got != "" {
		t.Fatalf("14-digit timestamp must not be a parent rcept_no, got %q", got)
	}
	if got := ExtractParentRceptNo("최초 제출 시각 : 20240913093015 접수번호 : 20240913000040", "20241004000100"); got != "20240913000040" {
		t.Fatalf("attached 접수번호 token must win over timestamp, got %q", got)
	}
}
