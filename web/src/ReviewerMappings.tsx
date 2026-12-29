import {useEffect, useState} from 'react';
import type {FormEvent} from 'react';
import {Banner} from '@astryxdesign/core/Banner';
import {Button} from '@astryxdesign/core/Button';
import {Dialog, DialogHeader} from '@astryxdesign/core/Dialog';
import {HStack, VStack} from '@astryxdesign/core/Layout';
import {List, ListItem} from '@astryxdesign/core/List';
import {Selector} from '@astryxdesign/core/Selector';
import {Heading, Text} from '@astryxdesign/core/Text';

type Mapping = {Login: string; Repository: string; GroupID: string; MemberID: string; MemberName: string};
type Repository = {Name: string; FeishuChatID: string};
type Group = {chat_id: string; name: string};
type Directory = {Accounts: {login: string; full_name: string}[]; Members: {member_id: string; name: string}[]};
type Editor = {kind: 'add'} | {kind: 'edit' | 'remove'; mapping: Mapping};

const endpoint = '/admin/reviewer-mappings';

async function read<T>(url: string, signal?: AbortSignal): Promise<T> {
  const response = await fetch(url, {signal});
  if (!response.ok) throw new Error((await response.text()).trim());
  return response.json() as Promise<T>;
}

export function ReviewerMappings({repositories, ready}: {repositories: Repository[]; ready: boolean}) {
  const [links, setLinks] = useState<Mapping[]>();
  const [notice, setNotice] = useState<{error: boolean; message: string}>();
  const [editor, setEditor] = useState<Editor>();
  const [repository, setRepository] = useState('');
  const [group, setGroup] = useState('');
  const [login, setLogin] = useState('');
  const [member, setMember] = useState('');
  const [groups, setGroups] = useState<Group[]>();
  const [directory, setDirectory] = useState<Directory>();
  const [groupsError, setGroupsError] = useState('');
  const [directoryError, setDirectoryError] = useState('');
  const [saveError, setSaveError] = useState('');
  const [saving, setSaving] = useState(false);
  const editing = editor?.kind === 'add' || editor?.kind === 'edit';

  useEffect(() => {
    const abort = new AbortController();
    read<Mapping[]>(endpoint, abort.signal).then(setLinks).catch(error => {
      if (!abort.signal.aborted) setNotice({error: true, message: error.message});
    });
    return () => abort.abort();
  }, []);

  useEffect(() => {
    if (!editing) return;
    const abort = new AbortController();
    read<Group[]>('/admin/feishu/groups', abort.signal).then(setGroups).catch(error => {
      if (!abort.signal.aborted) setGroupsError(error.message);
    });
    return () => abort.abort();
  }, [editing]);

  useEffect(() => {
    if (!editing || !repository || !group) return;
    const abort = new AbortController();
    const query = new URLSearchParams({repo: repository, group});
    read<Directory>('/admin/reviewer-options?' + query, abort.signal).then(setDirectory).catch(error => {
      if (!abort.signal.aborted) setDirectoryError(error.message);
    });
    return () => abort.abort();
  }, [editing, repository, group]);

  function open(next: Editor) {
    const saved = next.kind === 'add' ? undefined : next.mapping;
    const source = repositories.find(repo => repo.Name === saved?.Repository) ??
      repositories.find(repo => repo.FeishuChatID) ?? repositories[0];
    setRepository(source?.Name ?? '');
    setGroup(saved?.GroupID || source?.FeishuChatID || '');
    setLogin(saved?.Login ?? '');
    setMember(saved?.MemberID ?? '');
    setGroups(undefined);
    setDirectory(undefined);
    setGroupsError('');
    setDirectoryError('');
    setSaveError('');
    setNotice(undefined);
    setEditor(next);
  }

  function resetDirectory() {
    setDirectory(undefined);
    setDirectoryError('');
    setSaveError('');
    setMember('');
    if (editor?.kind === 'add') setLogin('');
  }

  function close() {
    if (!saving) setEditor(undefined);
  }

  async function save(event: FormEvent) {
    event.preventDefault();
    if (!editor || saving || (editor.kind !== 'remove' && !validSelection)) return;
    setSaving(true);
    setSaveError('');
    const previous = editor.kind === 'add' ? '' : editor.mapping.MemberID;
    const removing = editor.kind === 'remove';
    const path = `${endpoint}/${encodeURIComponent(login)}`;
    try {
      const response = removing
        ? await fetch(`${path}?${new URLSearchParams({member: previous})}`, {method: 'DELETE'})
        : await fetch(path, {
          method: 'PUT', headers: {'Content-Type': 'application/json'},
          body: JSON.stringify({Repository: repository, GroupID: group, MemberID: member, PreviousMemberID: previous}),
        });
      if (!response.ok) throw new Error((await response.text()).trim());
      setLinks(await read<Mapping[]>(endpoint));
      setEditor(undefined);
      setNotice({error: false, message: removing ? 'Mapping removed.' : 'Mapping saved.'});
    } catch (error) {
      setSaveError(error instanceof Error ? error.message : 'Unable to save the mapping.');
    } finally {
      setSaving(false);
    }
  }

  const members = directory?.Members ?? [];
  const names = new Map<string, number>();
  for (const person of members) names.set(person.name, (names.get(person.name) ?? 0) + 1);
  const validSelection = directory?.Accounts.some(account => account.login.toLowerCase() === login.toLowerCase()) &&
    members.some(person => person.member_id === member);
  const fail = saveError || groupsError || directoryError;
  return (
    <VStack gap={3}>
      <HStack hAlign="between" vAlign="center" gap={2} wrap="wrap">
        <Heading level={2}>Gitea ↔ Feishu mappings</Heading>
        <Button label="Add mapping" variant="primary" isDisabled={!ready || !repositories.length}
          onClick={() => open({kind: 'add'})} />
      </HStack>
      <Text type="supporting" color="secondary">
        These mappings take precedence over repository mappings when sending review notifications.
      </Text>
      {!ready && <Text type="supporting" color="secondary">Connect Gitea and a Feishu application to add mappings.</Text>}
      {notice && <Banner status={notice.error ? 'error' : 'success'} title={notice.message} />}
      {links?.length ? (
        <List density="balanced">
          {links.map(mapping => (
            <ListItem key={mapping.Login} label={'@' + mapping.Login} description={mapping.MemberName || mapping.MemberID}
              endContent={<HStack gap={1} wrap="wrap">
                <Button label="Edit" variant="ghost" isDisabled={!ready} onClick={() => open({kind: 'edit', mapping})} />
                <Button label="Remove" variant="ghost" onClick={() => open({kind: 'remove', mapping})} />
              </HStack>} />
          ))}
        </List>
      ) : links && <Text color="secondary">No central mappings.</Text>}
      {editor && (
        <Dialog isOpen onOpenChange={close} purpose="form" width={530} maxHeight="90dvh" padding={4}>
          <VStack gap={3}>
            <DialogHeader title={editor.kind === 'remove' ? 'Remove mapping' : editor.kind === 'edit' ? 'Edit mapping' : 'Add mapping'}
              onOpenChange={close} />
            <form onSubmit={save}>
              <VStack gap={3}>
                {fail && <Banner status="error" title={fail} />}
                {editor.kind === 'remove' ? (
                  <Text>Remove the central mapping for @{editor.mapping.Login}? Existing repository mappings can still apply.</Text>
                ) : (
                  <>
                    <Selector label="Repository for Gitea accounts" value={repository}
                      onChange={value => {
                        if (value === repository) return;
                        resetDirectory();
                        setRepository(value);
                      }}
                      options={repositories.map(repo => ({value: repo.Name, label: repo.Name}))}
                      isDisabled={saving} hasSearch isRequired />
                    <Selector label="Feishu group" value={group} onChange={value => {
                      if (value === group) return;
                      resetDirectory();
                      setGroup(value);
                    }}
                      options={(groups ?? []).map(item => ({value: item.chat_id, label: item.name || item.chat_id}))}
                      isDisabled={saving} isLoading={!groups && !groupsError} placeholder="Choose a group" hasSearch isRequired />
                    {editor.kind === 'edit' ? <Text>Gitea account · @{login}</Text> : (
                      <Selector label="Gitea account" value={login} onChange={setLogin}
                        options={(directory?.Accounts ?? []).map(account => ({
                          value: account.login,
                          label: account.full_name ? `${account.full_name} · @${account.login}` : `@${account.login}`,
                        }))}
                        isDisabled={!directory || saving} placeholder="Choose an account" hasSearch isRequired />
                    )}
                    <Selector label="Feishu member" value={member} onChange={setMember}
                      options={members.map(person => ({
                        value: person.member_id, label: person.name || person.member_id,
                        description: (names.get(person.name) ?? 0) > 1 ? person.member_id : undefined,
                      }))}
                      isLoading={Boolean(repository && group && !directory && !directoryError)}
                      isDisabled={!directory || saving} placeholder="Choose a member" hasSearch isRequired />
                  </>
                )}
                <HStack hAlign="end" gap={2}>
                  <Button label="Cancel" type="button" onClick={close} isDisabled={saving} />
                  <Button label={editor.kind === 'remove' ? 'Remove mapping' : 'Save mapping'} variant="primary" type="submit"
                    isDisabled={saving || (editor.kind !== 'remove' && !validSelection)} isLoading={saving} />
                </HStack>
              </VStack>
            </form>
          </VStack>
        </Dialog>
      )}
    </VStack>
  );
}
