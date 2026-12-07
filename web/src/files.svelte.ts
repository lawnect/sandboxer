// 파일 패널의 상태: 게스트 다운로드 폴더 목록과 올리기·내려받기 진행.
import { AgentError } from './agent/connection';
import { failureOf, type FileFailure } from './file-failure.ts';
import type { Guest } from './guest';
import { downloadFile, listFiles, uploadFile, type RemoteFile } from './transfer';

export type Job = {
  id: number;
  kind: 'upload' | 'download';
  name: string;
  size: number;
  done: number;
  state: 'waiting' | 'running' | 'done' | 'failed';
  // 실패했을 때 화면에 보일 종류. 게스트·브라우저가 준 영어 이유는 콘솔 로그에만 남긴다.
  failure?: FileFailure;
};

export class Files {
  list = $state.raw<RemoteFile[]>([]);
  loading = $state(false);
  failed = $state(false);
  jobs = $state<Job[]>([]);
  private guest: Guest | undefined;
  private nextId = 1;
  private refreshSeq = 0;
  // 올리기는 한 번에 하나씩 보낸다. 같은 게스트 명령과 vsock을 여럿이 다투지 않게 한다.
  private uploads: Promise<void> = Promise.resolve();
  private controller = new AbortController();

  attach(guest: Guest) {
    this.guest = guest;
    guest.signal.addEventListener('abort', () => this.controller.abort(), { once: true });
  }

  async refresh() {
    const guest = this.guest;
    if (!guest || this.controller.signal.aborted) return;
    const seq = ++this.refreshSeq;
    this.loading = true;
    try {
      const next = (await listFiles(guest)).sort((a, b) => b.modified - a.modified || a.name.localeCompare(b.name));
      if (seq !== this.refreshSeq || this.controller.signal.aborted) return;
      this.list = next;
      this.failed = false;
    } catch (error) {
      if (seq !== this.refreshSeq || this.controller.signal.aborted) return;
      console.error('Guest file list failed', error);
      this.failed = true;
    } finally {
      if (seq === this.refreshSeq) this.loading = false;
    }
  }

  private add(kind: Job['kind'], name: string, size: number): Job {
    const job: Job = { id: this.nextId++, kind, name, size, done: 0, state: 'waiting' };
    this.jobs = [job, ...this.jobs].slice(0, 20);
    // $state 배열 안의 객체는 프록시로 바뀌므로 목록에서 다시 꺼내 쓴다.
    return this.jobs.find((j) => j.id === job.id)!;
  }

  private fail(job: Job, action: string, error: unknown) {
    // 올리기·내려받기 실패는 이용자의 입력(이름, 용량)이나 게스트 상태 때문일 수 있어 경고로 남긴다. 이유는 그대로 싣는다.
    const failure = failureOf(error);
    console.warn(action + ' failed', JSON.stringify({ name: job.name, size: job.size, done: job.done, failure }), error);
    job.state = 'failed';
    job.failure = failure;
  }

  // 올릴 수 없는 항목(폴더 등)을 실패한 올리기 줄로 남겨 이용자가 이유를 보게 한다.
  reject(name: string, failure: FileFailure) {
    const job = this.add('upload', name, 0);
    job.state = 'failed';
    job.failure = failure;
  }

  upload(files: File[]) {
    for (const file of files) {
      const job = this.add('upload', file.name, file.size);
      this.uploads = this.uploads.then(async () => {
        const guest = this.guest;
        if (!guest || this.controller.signal.aborted) return this.fail(job, 'Upload', new AgentError('exited', 'The guest is not running'));
        job.state = 'running';
        try {
          await uploadFile(guest, file, (done) => { job.done = done; }, this.controller.signal);
          job.done = job.size;
          job.state = 'done';
        } catch (error) {
          this.fail(job, 'Upload', error);
        }
        await this.refresh();
      });
    }
  }

  async download(file: RemoteFile) {
    const guest = this.guest;
    if (!guest) return;
    const job = this.add('download', file.name, file.size);
    job.state = 'running';
    try {
      await downloadFile(guest, file.name, (done) => { job.done = done; }, file.size, this.controller.signal);
      job.done = Math.max(job.done, job.size);
      job.state = 'done';
    } catch (error) {
      this.fail(job, 'Download', error);
    }
  }
}
