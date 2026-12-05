# MoneyHooks API Git Workflow

## 基本ルール

- `master`と`development`へ直接commitまたはpushしない。変更は必ずPRで取り込む。
- `master`と`development`へのforce pushは禁止する。
- 1つのbranchとPRには、1つの目的に関係する変更だけを含める。
- 秘密情報、`.env`、ログ、build成果物をcommitしない。
- 自動化されたエージェントには [AGENTS.md](../AGENTS.md) のGit作業方針も適用する。

## Branch戦略

通常の機能追加、バグ修正、文書変更、refactorは `development` から作業branchを作り、同じbranchをPRのbaseにします。

### Branch名

形式は`<type>/<英語kebab-case-summary>`です。typeは用途別の接頭辞、summaryは変更内容を表す英語にします。summaryには小文字英数字とhyphenだけを使い、空白、日本語、underscoreを使いません。

| 種類 | 形式例 |
|---|---|
| 機能追加 | `feature/transaction-form` |
| バグ修正 | `fix/auth-redirect` |
| 文書 | `docs/local-setup` |
| Refactor | `refactor/api-error` |
| 保守作業 | `chore/update-dependencies` |
| Release準備 | `release/v1-2-0` |
| 緊急修正 | `hotfix/login-failure` |

branch名は変更内容が分かる具体的な語句にします。`feature/update`や`fix/bug`のような曖昧な名前は使用しません。

## Commit message

[Conventional Commits](https://www.conventionalcommits.org/)のtype分類を使い、次の形式にします。typeとscopeは英語の識別子、メッセージは日本語にします。

```text
<type>(<optional-scope>): <日本語による具体的な変更内容>
```

typeは次の分類を使用します。

| Type | 用途 |
|---|---|
| `feat` | ユーザーに提供する機能の追加・変更 |
| `fix` | 不具合修正 |
| `docs` | 文書だけの変更 |
| `refactor` | 振る舞いを変えないコード構造の変更 |
| `test` | テストの追加・修正 |
| `chore` | 通常の保守作業 |
| `build` | dependencyやbuild設定の変更 |
| `ci` | CI設定の変更 |

例:

```text
feat(transactions): 取引登録APIを追加
fix(auth): 無効なトークンのエラー応答を修正
docs: ローカル起動手順を整理
```

- 「更新」「修正」「作業」だけで終わらせず、何をどう変えたか記載する。
- 1 commitは1つの論理的変更にまとめる。
- commit messageは日本語で記載する。typeとscopeを除き、英語だけのメッセージにはしない。

## Pull Request

- PRタイトルはcommit messageと同じ`<type>(<optional-scope>): <日本語による具体的な変更内容>`形式にする。typeとscopeを除き、タイトルは日本語で記載する。
- PR本文は日本語で記載し、次の項目を必ず含める。
  - 変更概要
  - 影響範囲
  - 実行した確認
  - 未実行または失敗した確認（ない場合も「なし」と記載する）
- repositoryで有効なrequired checksをすべて通し、[変更範囲に応じた検証](DEVELOPMENT.md#検証)の結果をPRへ記載する。
- conflictを解消し、意図しないファイルや生成物が含まれていないことを確認する。

### PRのマージ

作業branchのコミットを統合先の履歴に残すため、PRはマージコミットで取り込む。GitHubでは「Create a merge commit」を選び、CLIでは `gh pr merge <PR番号> --merge --match-head-commit <確認済みのhead SHA>` を使う。マージ後に作業branchを削除する。

#### 開発ブランチへの複数PRのマージ

複数PRを `development` にマージする依頼では、以下の手順を自動で適用する。依頼には、対象PRの作業ブランチのリベース、競合解消、`--force-with-lease` による更新を含む。

1. 対象PRと取り込み先を確定する。指定順を優先し、順序の指定がなければ前提となるPRを先に取り込み、独立したPRは作成順で進める。
2. 1件目から、毎回 `git fetch origin development` で取り込み先を取得する。PRの元のhead SHAと差分を確認し、そのPRのコミットを最新の `origin/development` にリベースする。競合は、取り込み済みの変更とPRの意図を両方保つように解消する。依存関係の競合では、既に取り込んだ更新を保ち、対象の更新を適用してロックファイルを再生成する。
3. リベース後のPR差分を確認して関連する検証を実行する。作業ブランチの更新が必要なら、リベース前に確認したSHAを指定して `git push --force-with-lease=refs/heads/<作業ブランチ>:<元のhead SHA> origin HEAD:refs/heads/<作業ブランチ>` を使う。リモートで別の変更が入っていたら、最新の差分を確認し直す。
4. GitHub上のhead SHA、必須チェック、レビュー条件を確認し、マージ直前に取り込み先を再取得する。リベース後に取り込み先が進んでいたら同じPRを更新し直す。条件を満たしたら上記の方法でマージし、マージコミットの第1親が確認済みの取り込み先、第2親が確認済みのPR headであることを確かめる。最新の `origin/development` を取得してから次のPRへ進み、分岐と合流がPRごとに1つずつ並ぶ履歴にする。

競合を解消できない場合や、検証・権限などのマージ条件を満たせない場合は、そのPRで止め、残りのPRと理由を報告する。

## ReleaseとHotfix

- Release準備は `development` から `release/v1-2-0` 形式のbranchを作成し、通常のPRルールに従う。
- 本番リリースは `development` から `master` へPRを作り、取り込む。`master` への反映で[デプロイ workflow](../.github/workflows/deploy.yml)が実行される。
- 本番の緊急修正は `master` から `hotfix/<英語kebab-case-summary>` を作成し、`master` 向けのPRで取り込む。必要な修正は `development` にも反映する。
