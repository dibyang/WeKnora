-- The old constraint rejects a downgrade while any new grants still exist.
ALTER TABLE kb_document_grants
    DROP CONSTRAINT kb_document_grants_role_check,
    ALTER COLUMN role TYPE VARCHAR(8),
    ADD CONSTRAINT kb_document_grants_role_check CHECK (role IN ('viewer', 'editor'));
