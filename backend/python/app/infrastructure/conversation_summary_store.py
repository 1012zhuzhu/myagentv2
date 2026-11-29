
import sqlite3


class ConversationSummaryStore:
    def __init__(self, db_path: str):
        self.db_path = str(db_path)

    def _get_connection(self):
        conn = sqlite3.connect(self.db_path)
        conn.row_factory = sqlite3.Row
        return conn

    def initialize(self):
        conn = self._get_connection()

        try:
            conn.execute(
                """
                CREATE TABLE IF NOT EXISTS conversation_summaries (
                    conversation_id TEXT PRIMARY KEY,
                    summary TEXT NOT NULL,
                    covered_message_count INTEGER NOT NULL,
                    summary_version INTEGER NOT NULL DEFAULT 1,
                    model TEXT NOT NULL,
                    prompt_tokens INTEGER NOT NULL DEFAULT 0,
                    completion_tokens INTEGER NOT NULL DEFAULT 0,
                    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
                )
                """
            )
            conn.commit()
        finally:
            conn.close()

    def get_summary(self, conversation_id: str):
        conn = self._get_connection()

        try:
            row = conn.execute(
                """
                SELECT *
                FROM conversation_summaries
                WHERE conversation_id = ?
                """,
                (conversation_id,),
            ).fetchone()

            return dict(row) if row else None
        finally:
            conn.close()

    def save_summary(
        self,
        conversation_id: str,
        summary: str,
        covered_message_count: int,
        model: str,
        prompt_tokens: int = 0,
        completion_tokens: int = 0,
    ):
        conn = self._get_connection()

        try:
            conn.execute(
                """
                INSERT INTO conversation_summaries (
                    conversation_id,
                    summary,
                    covered_message_count,
                    summary_version,
                    model,
                    prompt_tokens,
                    completion_tokens,
                    updated_at
                )
                VALUES (?, ?, ?, 1, ?, ?, ?, CURRENT_TIMESTAMP)
                ON CONFLICT(conversation_id)
                DO UPDATE SET
                    summary = excluded.summary,
                    covered_message_count = excluded.covered_message_count,
                    summary_version =
                        conversation_summaries.summary_version + 1,
                    model = excluded.model,
                    prompt_tokens =
                        conversation_summaries.prompt_tokens
                        + excluded.prompt_tokens,
                    completion_tokens =
                        conversation_summaries.completion_tokens
                        + excluded.completion_tokens,
                    updated_at = CURRENT_TIMESTAMP
                """,
                (
                    conversation_id,
                    summary,
                    covered_message_count,
                    model,
                    prompt_tokens,
                    completion_tokens,
                ),
            )
            conn.commit()
        except Exception:
            conn.rollback()
            raise
        finally:
            conn.close()
