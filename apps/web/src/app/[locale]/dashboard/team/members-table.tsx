'use client';

import { useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import type { Member } from '@iris-gate/sdk-web';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { useFormatDateTime } from '@/lib/format';
import { RemoveMemberDialog } from './remove-member-dialog';

interface MembersTableProps {
  merchantId: string;
  currentUserId: string;
  members: Member[];
}

export function MembersTable({ merchantId, currentUserId, members }: MembersTableProps) {
  const t = useTranslations('team');
  const formatDateTime = useFormatDateTime();
  const heading = useRef<HTMLHeadingElement>(null);
  const [removing, setRemoving] = useState<Member | null>(null);

  return (
    <section aria-labelledby="members-title" className="space-y-3">
      <h2
        id="members-title"
        ref={heading}
        tabIndex={-1}
        className="font-serif text-xl text-foreground outline-none"
      >
        {t('members.title')}
      </h2>
      <div className="rounded-md border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t('members.columns.name')}</TableHead>
              <TableHead>{t('members.columns.email')}</TableHead>
              <TableHead>{t('members.columns.role')}</TableHead>
              <TableHead>{t('members.columns.joined')}</TableHead>
              <TableHead>
                <span className="sr-only">{t('actions_column')}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {members.map((member) => (
              <TableRow key={member.user_id}>
                <TableCell className="font-medium">
                  <div className="flex items-center gap-2">
                    {member.name}
                    {member.user_id === currentUserId && (
                      <Badge variant="outline">{t('members.you')}</Badge>
                    )}
                  </div>
                </TableCell>
                <TableCell>{member.email}</TableCell>
                <TableCell>{t(`roles.${member.role}`)}</TableCell>
                <TableCell>{formatDateTime(member.created_at)}</TableCell>
                <TableCell className="text-right">
                  {member.role !== 'owner' && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      aria-label={t('members.remove_label', { name: member.name })}
                      onClick={() => setRemoving(member)}
                    >
                      {t('members.remove')}
                    </Button>
                  )}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      {removing && (
        <RemoveMemberDialog
          merchantId={merchantId}
          member={removing}
          isSelf={removing.user_id === currentUserId}
          onClose={() => setRemoving(null)}
          fallbackFocus={heading}
        />
      )}
    </section>
  );
}
