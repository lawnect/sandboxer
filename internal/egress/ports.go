package egress

// AbusePorts는 남용에 쓰이는 목적지 포트다(메일 전송, 파일 공유 등).
// 관리 콘솔은 이 포트를 허용 목록에 넣지 못하게 막고, 프록시도 저장된 값과 무관하게 이 포트로는 나가지 않는다.
// 저장소를 직접 고치거나 오래된 설정이 남아 있어도 닫힌 채로 있게 하려는 이중 장치다.
var AbusePorts = map[uint16]string{
	25: "mail relay", 135: "RPC", 137: "NetBIOS", 138: "NetBIOS", 139: "NetBIOS", 445: "SMB", 465: "mail relay", 587: "mail relay",
}
