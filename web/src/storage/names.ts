// 디스크 이름 규칙. (호스트, subject) 쌍과 이미지 id에서 IndexedDB 데이터베이스 이름과 잠금 이름을 만든다.
//
// ## 목적
// - 사용자마다 디스크를 갈라 둔다. 이름에는 호스트나 subject가 그대로 나오지 않고 쌍의 해시만 든다.
// - 시스템 디스크는 이미지 id가 이름에 들어가, 이미지가 바뀌면 옛 시스템 디스크를 이름만 보고 가려낸다.
//
// ## 불변식
// - 같은 (호스트, subject)는 언제나 같은 이름이고, 다른 쌍은 이름이 다르다(해시 128비트).
// - 쌍을 이어 붙일 때 길이를 앞에 붙여 ("ab","c")와 ("a","bc")가 같은 값이 되지 않는다.

export type DiskNames = {
  // 쌍의 해시(32자리 16진수).
  pair: string;
  home: string;
  system: string;
  // 이 쌍의 시스템 디스크 이름 앞부분. 이미지가 바뀌어 남은 옛 디스크를 찾는 데 쓴다.
  systemPrefix: string;
  // 같은 쌍을 한 창만 쓰게 하는 Web Lock 이름.
  lock: string;
};

const encoder = new TextEncoder();

export async function pairHash(host: string, subject: string): Promise<string> {
  const text = `sandboxer-disk\0${host.length}:${host}\0${subject.length}:${subject}`;
  const digest = new Uint8Array(await crypto.subtle.digest('SHA-256', encoder.encode(text)));
  return [...digest.subarray(0, 16)].map((b) => b.toString(16).padStart(2, '0')).join('');
}

// imageId는 이미지 매니페스트의 SHA-256(16진수)이다. 앞 16자리면 이미지를 구별하기에 충분하다.
export async function diskNames(host: string, subject: string, imageId: string): Promise<DiskNames> {
  if (!/^[0-9a-f]{16,}$/i.test(imageId)) throw new Error('The image id must be a hexadecimal hash');
  const pair = await pairHash(host, subject);
  const systemPrefix = `sbx-${pair}-system-`;
  return {
    pair,
    home: `sbx-${pair}-home`,
    system: systemPrefix + imageId.slice(0, 16).toLowerCase(),
    systemPrefix,
    lock: `sandboxer-disk-${pair}`,
  };
}
