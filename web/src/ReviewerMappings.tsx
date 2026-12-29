import {useEffect, useState} from 'react';
import type {FormEvent} from 'react';
import {Banner} from '@astryxdesign/core/Banner';
import {Button} from '@astryxdesign/core/Button';
import {Dialog, DialogHeader} from '@astryxdesign/core/Dialog';
import {HStack, VStack} from '@astryxdesign/core/Layout';
import {List, ListItem} from '@astryxdesign/core/List';
import {Heading, Text} from '@astryxdesign/core/Text';
import {TextInput} from '@astryxdesign/core/TextInput';

type Mapping = {Login: string; FeishuEmail: string; MemberID: string; MemberName: string};
type Editor = {kind: 'add'} | {kind: 'edit' | 'remove'; mapping: Mapping};

const endpoint = '/admin/reviewer-mappings';

async function readMappings(signal?: AbortSignal): Promise<Mapping[]> {
  const response = await fetch(endpoint, {signal});
  if (!response.ok) throw new Error((await response.text()).trim());
  return response.json() as Promise<Mapping[]>;
}

export function ReviewerMappings({ready}: {ready: boolean}) {
  const [links, setLinks] = useState<Mapping[]>();
  const [notice, setNotice] = useState<{error: boolean; message: string}>();
  const [editor, setEditor] = useState<Editor>();
  const [login, setLogin] = useState('');
  const [email, setEmail] = useState('');
  const [saveError, setSaveError] = useState('');
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    const abort = new AbortController();
    readMappings(abort.signal).then(setLinks).catch(error => {
      if (!abort.signal.aborted) setNotice({error: true, message: error.message});
    });
    return () => abort.abort();
  }, []);

  function open(next: Editor) {
    const saved = next.kind === 'add' ? undefined : next.mapping;
    setLogin(saved?.Login ?? '');
    setEmail(saved?.FeishuEmail ?? '');
    setSaveError('');
    setNotice(undefined);
    setEditor(next);
  }

  function close() {
    if (!saving) setEditor(undefined);
  }

  const validInput = Boolean(login.trim() && email.trim());

  async function save(event: FormEvent) {
    event.preventDefault();
    if (!editor || saving || (editor.kind !== 'remove' && !validInput)) return;
    setSaving(true);
    setSaveError('');
    const previous = editor.kind === 'add' ? '' : editor.mapping.MemberID;
    const removing = editor.kind === 'remove';
    const path = `${endpoint}/${encodeURIComponent(login.trim())}`;
    try {
      const response = removing
        ? await fetch(`${path}?${new URLSearchParams({member: previous})}`, {method: 'DELETE'})
        : await fetch(path, {
          method: 'PUT', headers: {'Content-Type': 'application/json'},
          body: JSON.stringify({FeishuEmail: email.trim(), PreviousMemberID: previous}),
        });
      if (!response.ok) throw new Error((await response.text()).trim());
      setLinks(await readMappings());
      setEditor(undefined);
      setNotice({error: false, message: removing ? 'Mapping removed.' : 'Mapping saved.'});
    } catch (error) {
      setSaveError(error instanceof Error ? error.message : 'Unable to save the mapping.');
    } finally {
      setSaving(false);
    }
  }

  return (
    <VStack gap={3}>
      <HStack hAlign="between" vAlign="center" gap={2} wrap="wrap">
        <Heading level={2}>Gitea ↔ Feishu mappings</Heading>
        <Button label="Add mapping" variant="primary" isDisabled={!ready} onClick={() => open({kind: 'add'})} />
      </HStack>
      {!ready && <Text type="supporting" color="secondary">Connect Gitea and a Feishu application to add mappings.</Text>}
      {notice && <Banner status={notice.error ? 'error' : 'success'} title={notice.message} />}
      {links?.length ? (
        <List density="balanced">
          {links.map(mapping => (
            <ListItem key={mapping.Login} label={'@' + mapping.Login}
              description={mapping.FeishuEmail || mapping.MemberName || mapping.MemberID}
              endContent={<HStack gap={1} wrap="wrap">
                <Button label="Edit" variant="ghost" isDisabled={!ready} onClick={() => open({kind: 'edit', mapping})} />
                <Button label="Remove" variant="ghost" onClick={() => open({kind: 'remove', mapping})} />
              </HStack>} />
          ))}
        </List>
      ) : links && <Text color="secondary">No central mappings.</Text>}
      {editor && (
        <Dialog isOpen onOpenChange={close} purpose="form" width={460} maxHeight="90dvh" padding={4}>
          <VStack gap={3}>
            <DialogHeader title={editor.kind === 'remove' ? 'Remove mapping' : editor.kind === 'edit' ? 'Edit mapping' : 'Add mapping'}
              onOpenChange={close} />
            <form onSubmit={save}>
              <VStack gap={3}>
                {saveError && <Banner status="error" title={saveError} />}
                {editor.kind === 'remove' ? (
                  <Text>Remove the central mapping for @{editor.mapping.Login}?</Text>
                ) : (
                  <>
                    <TextInput label="Gitea username" value={login} onChange={setLogin}
                      placeholder="e.g. vincent" autoComplete="off" isReadOnly={saving || editor.kind === 'edit'} isRequired />
                    <TextInput label="Feishu work email" type="email" value={email} onChange={setEmail}
                      placeholder="e.g. name@example.com" autoComplete="off" isReadOnly={saving} isRequired />
                  </>
                )}
                <HStack hAlign="end" gap={2}>
                  <Button label="Cancel" type="button" onClick={close} isDisabled={saving} />
                  <Button label={editor.kind === 'remove' ? 'Remove mapping' : 'Save mapping'} variant="primary" type="submit"
                    isDisabled={saving || (editor.kind !== 'remove' && !validInput)} isLoading={saving} />
                </HStack>
              </VStack>
            </form>
          </VStack>
        </Dialog>
      )}
    </VStack>
  );
}
