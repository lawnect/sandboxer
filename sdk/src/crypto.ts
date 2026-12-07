// 호스트가 비밀값에서 값을 도출하고 JWT에 서명하는 도구들.
import { createHash, createHmac, createPrivateKey, hkdfSync, randomBytes, sign, type KeyObject } from 'node:crypto';

export type Secret = string | Uint8Array;

// 비밀값은 32바이트 이상이어야 한다. 문자열이면 UTF-8 바이트로 쓴다.
export function secretBytes(name: string, secret: Secret): Buffer {
  const bytes = typeof secret === 'string' ? Buffer.from(secret, 'utf8') : Buffer.from(secret);
  if (bytes.length < 32) throw new RangeError(name + ' must be at least 32 bytes');
  return bytes;
}

export const random = (bytes: number) => randomBytes(bytes).toString('base64url');

export const fingerprint = (value: string) => createHash('sha256').update(value).digest('base64url');

// 사용자 id에서 호스트가 쓰는 불투명한 subject를 만든다. 원래 id나 이메일은 들어가지 않고, 비밀값 없이는 거꾸로 알 수 없다.
export function deriveSubject(secret: Buffer, hostId: string, userId: string): string {
  return createHmac('sha256', secret).update('sandboxer/subject/v1\0' + hostId + '\0' + userId).digest('base64url');
}

// (호스트, subject)마다 결정적인 디스크 열쇠(32바이트, base64url). 페이지는 저장하지 않는다.
export function deriveDiskKey(secret: Buffer, hostId: string, subject: string): string {
  return Buffer.from(hkdfSync('sha256', secret, 'sandboxer/disk-key/v1', hostId + '\0' + subject, 32)).toString('base64url');
}

// 같은 subject의 모든 세션이 같은 프록시 세션 id(sid)로 연장할 수 있게 하는 안정된 값.
export function deriveSandboxId(secret: Buffer, hostId: string, subject: string): string {
  return createHmac('sha256', secret).update('sandboxer/sid/v1\0' + hostId + '\0' + subject).digest().subarray(0, 16).toString('base64url');
}

export type SigningKey = { kid: string; privateKey: string | Buffer | KeyObject };

export type Claims = { iss: string; aud: string; sub: string; sid: string; iat: number; exp: number; jti: string };

// EdDSA(Ed25519)나 ES256(P-256)으로 JWT에 서명한다. 다른 키 종류는 만들 때 거절한다.
export class Signer {
  readonly kid: string;
  readonly algorithm: 'EdDSA' | 'ES256';
  private key: KeyObject;

  constructor(options: SigningKey) {
    if (!/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/.test(options.kid)) throw new RangeError('the key id is empty or has unsupported characters');
    this.kid = options.kid;
    this.key = typeof options.privateKey === 'object' && 'type' in options.privateKey && (options.privateKey as KeyObject).type === 'private'
      ? (options.privateKey as KeyObject)
      : createPrivateKey(options.privateKey as string | Buffer);
    const type = this.key.asymmetricKeyType;
    if (type === 'ed25519') this.algorithm = 'EdDSA';
    else if (type === 'ec' && this.key.asymmetricKeyDetails?.namedCurve === 'prime256v1') this.algorithm = 'ES256';
    else throw new RangeError('the signing key must be Ed25519 or P-256');
  }

  sign(claims: Claims): string {
    const encode = (value: object) => Buffer.from(JSON.stringify(value)).toString('base64url');
    const text = encode({ alg: this.algorithm, kid: this.kid, typ: 'JWT' }) + '.' + encode(claims);
    const signature = this.algorithm === 'EdDSA'
      ? sign(null, Buffer.from(text), this.key)
      : sign('sha256', Buffer.from(text), { key: this.key, dsaEncoding: 'ieee-p1363' });
    return text + '.' + signature.toString('base64url');
  }
}
