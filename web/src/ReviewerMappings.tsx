import {useEffect, useMemo, useState} from 'react';
import type {FormEvent} from 'react';
import {Banner} from '@astryxdesign/core/Banner';
import {Button} from '@astryxdesign/core/Button';
import {Dialog, DialogHeader} from '@astryxdesign/core/Dialog';
import {HStack, VStack} from '@astryxdesign/core/Layout';
import {List, ListItem} from '@astryxdesign/core/List';
import {Selector} from '@astryxdesign/core/Selector';
import {Heading, Text} from '@astryxdesign/core/Text';
import {Typeahead} from '@astryxdesign/core/Typeahead';
import type {SearchSource} from '@astryxdesign/core/Typeahead';

type Mapping = {Login: string; FeishuEmail: string; MemberID: string; MemberName: string};
type Editor = {kind: 'add'} | {kind: 'edit' | 'remove'; mapping: Mapping};
type AccountOption = {id: string; label: string};

const endpoint = '/admin/reviewer-mappings';

async function readMappings(signal?: AbortSignal): Promise<Mapping[]> {
  const response = await fetch(endpoint, {signal});
  if (!response.ok) throw new Error((await response.text()).trim());
  return response.json() as Promise<Mapping[]>;
}

async function readFeishuUsers(signal: AbortSignal): Promise<AccountOption[]> {
  const response = await fetch(`${endpoint}/feishu-users`, {
    method: 'POST', headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({Query: ''}), signal,
  });
  if (!response.ok) throw new Error((await response.text()).trim());
  return response.json() as Promise<AccountOption[]>;
}

function giteaAccountSource(setError: (message: string) => void): SearchSource<AccountOption> {
  let active: AbortController | undefined;
  async function search(query: string): Promise<AccountOption[]> {
    active?.abort();
    const request = new AbortController();
    active = request;
    setError('');
    try {
      const response = await fetch(`${endpoint}/gitea-users?${new URLSearchParams({q: query})}`, {signal: request.signal});
      if (!response.ok) throw new Error((await response.text()).trim());
      return await response.json() as AccountOption[];
    } catch (error) {
      if (!request.signal.aborted) setError(error instanceof Error ? error.message : 'Unable to load users.');
      return [];
    }
  }
  return {search, bootstrap: () => search(''), cancel: () => active?.abort()};
}

export function ReviewerMappings({ready}: {ready: boolean}) {
  const [links, setLinks] = useState<Mapping[]>();
  const [notice, setNotice] = useState<{error: boolean; message: string}>();
  const [editor, setEditor] = useState<Editor>();
  const [giteaUser, setGiteaUser] = useState<AccountOption | null>(null);
  const [feishuUsers, setFeishuUsers] = useState<AccountOption[]>();
  const [memberID, setMemberID] = useState('');
  const [giteaError, setGiteaError] = useState('');
  const [feishuError, setFeishuError] = useState('');
  const [saveError, setSaveError] = useState('');
  const [saving, setSaving] = useState(false);
  const giteaSource = useMemo(() => giteaAccountSource(setGiteaError), []);
  const feishuOptions = useMemo(() => {
    const users = feishuUsers ?? [];
    const names = new Map<string, number>();
    for (const {label} of users) names.set(label, (names.get(label) ?? 0) + 1);
    return users.map(({id, label}) => ({
      value: id, label, description: names.get(label) === 1 ? undefined : id,
    }));
  }, [feishuUsers]);

  useEffect(() => {
    const abort = new AbortController();
    readMappings(abort.signal).then(setLinks).catch(error => {
      if (!abort.signal.aborted) setNotice({error: true, message: error.message});
    });
    return () => abort.abort();
  }, []);

  useEffect(() => {
    if (!editor || editor.kind === 'remove') return;
    const abort = new AbortController();
    readFeishuUsers(abort.signal).then(setFeishuUsers).catch(error => {
      if (!abort.signal.aborted) setFeishuError(error instanceof Error ? error.message : 'Unable to load Feishu users.');
    });
    return () => abort.abort();
  }, [editor]);

  function open(next: Editor) {
    const saved = next.kind === 'add' ? undefined : next.mapping;
    setGiteaUser(saved ? {id: saved.Login, label: '@' + saved.Login} : null);
    setMemberID(saved?.MemberID ?? '');
    setFeishuUsers(undefined);
    setGiteaError('');
    setFeishuError('');
    setSaveError('');
    setNotice(undefined);
    setEditor(next);
  }

  function close() {
    if (!saving) setEditor(undefined);
  }

  const validInput = Boolean(giteaUser && feishuUsers?.some(user => user.id === memberID));

  async function save(event: FormEvent) {
    event.preventDefault();
    if (!editor || !giteaUser || saving || (editor.kind !== 'remove' && !validInput)) return;
    setSaving(true);
    setSaveError('');
    const previous = editor.kind === 'add' ? '' : editor.mapping.MemberID;
    const removing = editor.kind === 'remove';
    const path = `${endpoint}/${encodeURIComponent(giteaUser.id)}`;
    try {
      const response = removing
        ? await fetch(`${path}?${new URLSearchParams({member: previous})}`, {method: 'DELETE'})
        : await fetch(path, {
          method: 'PUT', headers: {'Content-Type': 'application/json'},
          body: JSON.stringify({SelectedMemberID: memberID, PreviousMemberID: previous}),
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
              description={mapping.MemberName || mapping.FeishuEmail || mapping.MemberID}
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
                    <Typeahead label="Gitea user" value={giteaUser} onChange={setGiteaUser} searchSource={giteaSource}
                      placeholder="Search by name or username" hasEntriesOnFocus
                      status={giteaError ? {type: 'error', message: giteaError} : undefined}
                      isDisabled={saving || editor.kind === 'edit'} isRequired />
                    <Selector label="Feishu user" value={memberID} onChange={setMemberID} options={feishuOptions}
                      placeholder="Choose a Feishu user" hasSearch emptyText="No users visible to the bot."
                      isLoading={!feishuUsers && !feishuError}
                      status={feishuError ? {type: 'error', message: feishuError} : undefined}
                      isDisabled={saving || !feishuUsers} isRequired />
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
