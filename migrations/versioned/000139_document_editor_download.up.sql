ALTER TABLE kb_document_grants
    DROP CONSTRAINT kb_document_grants_role_check,
    ALTER COLUMN role TYPE VARCHAR(16),
    ADD CONSTRAINT kb_document_grants_role_check CHECK (role IN ('viewer', 'editor', 'editor_download'));
