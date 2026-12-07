// Package guestagent는 게스트 안에서 root로 도는 에이전트 데몬이다.
//
// 페이지가 `sandboxer-guest agent`를 콘솔 채널(표준 입출력 파이프)로 띄우고, 이 패키지가 길이 접두 JSON
// 프레임으로 요청을 받아 명령 실행·파일·브라우저 조작을 처리한다. 이 프로토콜은 호스트 쪽 공개
// 프로토콜과 별개인 내부 프로토콜이다(protocol/ 문서 참고).
//
// 권한 원칙: 데몬 자신의 root 동작은 시작·정리·화면 시작에 한정한다. agent 요청으로 하는 모든 동작은
// agent 또는 browser 자격의 별도 프로세스가 한다.
package guestagent

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// 프로토콜 판 번호. 호환되지 않게 바뀌면 올린다.
const ProtocolVersion = 1

// 한 프레임 페이로드의 상한(바이트). 이보다 큰 데이터는 조각으로 나눠 보낸다.
const MaxFrameBytes = 4 << 20

// 데이터 조각 하나의 원본 크기(바이트). base64로 늘어난 뒤에도 프레임 상한보다 훨씬 작다.
const ChunkBytes = 48 << 10

// 프레임 길이를 4바이트 빅엔디언 정수로 앞에 붙인다.
const headerBytes = 4

// ErrFrameTooLarge는 상한을 넘는 길이가 선언된 경우다. 길이 접두 스트림은 이 뒤로 동기를 잃는다.
var ErrFrameTooLarge = errors.New("frame exceeds the size limit")

// ReadFrame은 길이 접두 프레임 하나의 페이로드를 읽는다. 선언된 길이가 limit을 넘으면 본문을 읽지 않고 거절한다.
// 입력이 프레임 경계에서 끝나면 io.EOF, 중간에서 끊기면 io.ErrUnexpectedEOF다.
func ReadFrame(r io.Reader, limit int) ([]byte, error) {
	var header [headerBytes]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(header[:])
	if n == 0 {
		return nil, errors.New("empty frame")
	}
	if int64(n) > int64(limit) {
		return nil, fmt.Errorf("%w: %d > %d", ErrFrameTooLarge, n, limit)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return payload, nil
}

// AppendFrame은 길이 접두와 페이로드를 dst 뒤에 붙여 돌려준다. 한 번의 Write로 내보내 프레임이 섞이지 않게 한다.
func AppendFrame(dst, payload []byte) []byte {
	var header [headerBytes]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(payload)))
	dst = append(dst, header[:]...)
	return append(dst, payload...)
}

// WriteFrame은 프레임 하나를 w에 한 번의 Write로 쓴다.
func WriteFrame(w io.Writer, payload []byte, limit int) error {
	if len(payload) == 0 {
		return errors.New("empty frame")
	}
	if len(payload) > limit {
		return fmt.Errorf("%w: %d > %d", ErrFrameTooLarge, len(payload), limit)
	}
	_, err := w.Write(AppendFrame(make([]byte, 0, headerBytes+len(payload)), payload))
	return err
}
