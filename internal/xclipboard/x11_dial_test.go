package xclipboard

import "testing"

// 연결을 닫자마자 다시 맺어도 연결이 실패하지 않아야 한다. Dial이 일시적인 핸드셰이크 실패를 다시 시도하기 전에는
// 열에 하나쯤 서버가 연결을 끊었다(Xvfb).
func TestXDialSurvivesRapidReconnects(t *testing.T) {
	dialX(t).Close() // DISPLAY가 없으면 여기서 건너뛴다.
	for i := 0; i < 200; i++ {
		x, err := Dial("")
		if err != nil {
			t.Fatalf("dial %d: %v", i, err)
		}
		x.Close()
	}
}
